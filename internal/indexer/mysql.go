package indexer

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// MySQL capability flags (MySQL 4.1+ Client/Server Protocol).
const (
	mysqlCapLongPassword     uint32 = 0x00000001
	mysqlCapConnectWithDB    uint32 = 0x00000008
	mysqlCapProtocol41       uint32 = 0x00000200
	mysqlCapSSL              uint32 = 0x00000800
	mysqlCapTransactions     uint32 = 0x00002000
	mysqlCapSecureConnection uint32 = 0x00008000
	mysqlCapPluginAuth       uint32 = 0x00080000
)

// MySQLConfig holds parsed connection parameters for MySQLSource.
type MySQLConfig struct {
	Addr     string
	User     string
	Password string
	Database string
	UseTLS   bool
	Timeout  time.Duration
}

// ParseMySQLDSN accepts either URL form ("mysql://user:pass@host:3306/db?tls=true")
// or Go driver form ("user:pass@tcp(host:3306)/db?tls=false").
func ParseMySQLDSN(dsn string) (MySQLConfig, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return MySQLConfig{}, errors.New("empty mysql DSN")
	}
	if strings.HasPrefix(dsn, "mysql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return MySQLConfig{}, fmt.Errorf("invalid mysql URL: %w", err)
		}
		addr := u.Host
		if !strings.Contains(addr, ":") {
			addr += ":3306"
		}
		pass, _ := u.User.Password()
		return MySQLConfig{
			Addr:     addr,
			User:     u.User.Username(),
			Password: pass,
			Database: strings.TrimPrefix(u.Path, "/"),
			UseTLS:   u.Query().Get("tls") == "true",
		}, nil
	}
	// Parse user:pass@tcp(host:port)/db?params
	var cfg MySQLConfig
	rest := dsn
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		creds := rest[:at]
		rest = rest[at+1:]
		if col := strings.IndexByte(creds, ':'); col >= 0 {
			cfg.User = creds[:col]
			cfg.Password = creds[col+1:]
		} else {
			cfg.User = creds
		}
	}
	if qIdx := strings.IndexByte(rest, '?'); qIdx >= 0 {
		vals, _ := url.ParseQuery(rest[qIdx+1:])
		cfg.UseTLS = vals.Get("tls") == "true"
		rest = rest[:qIdx]
	}
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		cfg.Database = rest[slash+1:]
		rest = rest[:slash]
	}
	rest = strings.TrimPrefix(rest, "tcp(")
	rest = strings.TrimSuffix(rest, ")")
	if rest == "" {
		rest = "127.0.0.1:3306"
	} else if !strings.Contains(rest, ":") {
		rest += ":3306"
	}
	cfg.Addr = rest
	return cfg, nil
}

// MySQLSource reads MySQL 5.7+ / 8.0+ / TiDB / MariaDB tables over pure-Go wire protocol (Spec M3).
type MySQLSource struct {
	Config MySQLConfig
}

// NewMySQLSource parses dsn and constructs a MySQLSource.
func NewMySQLSource(dsn string) (*MySQLSource, error) {
	cfg, err := ParseMySQLDSN(dsn)
	if err != nil {
		return nil, err
	}
	return &MySQLSource{Config: cfg}, nil
}

func mysqlIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func mysqlTableIdent(name string) string {
	if s, t, ok := strings.Cut(name, "."); ok {
		if s == "public" {
			return mysqlIdent(t)
		}
		return mysqlIdent(s) + "." + mysqlIdent(t)
	}
	return mysqlIdent(name)
}

func mysqlQuoteLiteral(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case 0:
			b.WriteString(`\0`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '"':
			b.WriteString(`\"`)
		case '\x1a':
			b.WriteString(`\Z`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func mysqlSelectList(p *sourcePlan) string {
	parts := make([]string, 0, len(p.columns)+1)
	for _, c := range p.columns {
		parts = append(parts, mysqlIdent(c.col))
	}
	if p.tsCol != "" {
		parts = append(parts, mysqlIdent(p.tsCol))
	}
	return strings.Join(parts, ", ")
}

// ReadChanges reads MySQL rows modified after (afterTS, afterPK) in timestamp order.
func (s *MySQLSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	ts, pk := mysqlIdent(p.tsCol), mysqlIdent(p.pkCol)
	where := "1=1"
	if afterTS != nil {
		tsLit := mysqlQuoteLiteral(afterTS.UTC().Format("2006-01-02 15:04:05.999999"))
		pkLit := mysqlQuoteLiteral(afterPK)
		where = fmt.Sprintf("(%s > %s OR (%s = %s AND CAST(%s AS CHAR) > %s))", ts, tsLit, ts, tsLit, pk, pkLit)
	}
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL AND %s ORDER BY %s ASC, CAST(%s AS CHAR) ASC LIMIT %d",
		mysqlSelectList(p), mysqlTableIdent(p.table), ts, where, ts, pk, limit)
	rawRows, err := s.QueryTextRows(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("mysql read %s: %w", p.table, err)
	}
	return decodeMySQLPlanRows(p, rawRows)
}

// ReadPage reads one page of a full snapshot from MySQL in primary-key order.
func (s *MySQLSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	pk := mysqlIdent(p.pkCol)
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE CAST(%s AS CHAR) > %s ORDER BY CAST(%s AS CHAR) ASC LIMIT %d",
		mysqlSelectList(p), mysqlTableIdent(p.table), pk, mysqlQuoteLiteral(afterPK), pk, limit)
	rawRows, err := s.QueryTextRows(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("mysql read %s: %w", p.table, err)
	}
	return decodeMySQLPlanRows(p, rawRows)
}

// ReadJoinPairs reads every non-null (from, to) pair from a MySQL many-to-many join table.
func (s *MySQLSource) ReadJoinPairs(ctx context.Context, jt *spec.JoinTable) ([]string, []string, error) {
	fc, tc := mysqlIdent(jt.FromColumn), mysqlIdent(jt.ToColumn)
	sql := fmt.Sprintf("SELECT CAST(%s AS CHAR), CAST(%s AS CHAR) FROM %s WHERE %s IS NOT NULL AND %s IS NOT NULL",
		fc, tc, mysqlTableIdent(jt.Table), fc, tc)
	rawRows, err := s.QueryTextRows(ctx, sql)
	if err != nil {
		return nil, nil, fmt.Errorf("mysql read %s: %w", jt.Table, err)
	}
	var from, to []string
	for _, row := range rawRows {
		if len(row) >= 2 && row[0] != nil && row[1] != nil {
			from = append(from, *row[0])
			to = append(to, *row[1])
		}
	}
	return from, to, nil
}

func decodeMySQLPlanRows(p *sourcePlan, rawRows [][]*string) ([]objstore.SourceRow, error) {
	out := make([]objstore.SourceRow, 0, len(rawRows))
	wantCols := len(p.columns)
	if p.tsCol != "" {
		wantCols++
	}
	for _, raw := range rawRows {
		if len(raw) < wantCols {
			return nil, fmt.Errorf("mysql result returned %d columns, expected %d", len(raw), wantCols)
		}
		r := objstore.SourceRow{Props: make(map[string]any, len(p.columns)), TS: time.Now().UTC()}
		if p.tsCol != "" && raw[len(p.columns)] != nil {
			tv, err := normalize(spec.TTimestamp, *raw[len(p.columns)])
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", p.tsCol, err)
			}
			r.TS = tv.(time.Time)
		}
		for i, c := range p.columns {
			var cell any
			if raw[i] != nil {
				cell = *raw[i]
			}
			v, err := normalize(c.base, cell)
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", c.col, err)
			}
			r.Props[c.prop] = v
			if c.prop == p.ot.PrimaryKey && v != nil {
				r.PK = fmt.Sprint(v)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// QueryTextRows opens a MySQL wire connection, completes handshake/auth, executes sql via COM_QUERY,
// and returns the text resultset rows (nil *string denotes SQL NULL).
func (s *MySQLSource) QueryTextRows(ctx context.Context, sql string) ([][]*string, error) {
	mc, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer mc.close()

	// Normalize session timezone to UTC for consistent timestamp cursors.
	if _, err := mc.query("SET SESSION time_zone = '+00:00'"); err != nil {
		return nil, err
	}
	return mc.query(sql)
}

type mysqlConn struct {
	conn net.Conn
	seq  byte
}

func (c *mysqlConn) close() {
	// Best-effort COM_QUIT (0x01)
	c.seq = 0
	_ = c.writePacket([]byte{0x01})
	_ = c.conn.Close()
}

func (c *mysqlConn) readPacket() ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(c.conn, hdr[:]); err != nil {
		return nil, err
	}
	length := int(uint32(hdr[0]) | uint32(hdr[1])<<8 | uint32(hdr[2])<<16)
	c.seq = hdr[3] + 1
	if length == 0 {
		return nil, nil
	}
	if length > 64<<20 {
		return nil, fmt.Errorf("mysql packet exceeds 64MiB (%d)", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.conn, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func (c *mysqlConn) writePacket(payload []byte) error {
	length := len(payload)
	hdr := [4]byte{byte(length), byte(length >> 8), byte(length >> 16), c.seq}
	c.seq++
	if _, err := c.conn.Write(hdr[:]); err != nil {
		return err
	}
	_, err := c.conn.Write(payload)
	return err
}

func (s *MySQLSource) connect(ctx context.Context) (*mysqlConn, error) {
	timeout := s.Config.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	rawConn, err := d.DialContext(ctx, "tcp", s.Config.Addr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	mc := &mysqlConn{conn: rawConn}

	// 1. Read Initial Handshake Packet (v10)
	greet, err := mc.readPacket()
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("mysql greeting: %w", err)
	}
	if len(greet) > 0 && greet[0] == 0xff {
		_ = rawConn.Close()
		return nil, parseMySQLError(greet)
	}
	scramble, plugin, serverCaps, err := parseMySQLGreeting(greet)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}

	clientCaps := mysqlCapLongPassword | mysqlCapProtocol41 | mysqlCapTransactions | mysqlCapSecureConnection | mysqlCapPluginAuth
	if s.Config.Database != "" {
		clientCaps |= mysqlCapConnectWithDB
	}
	if s.Config.UseTLS && (serverCaps&mysqlCapSSL) != 0 {
		clientCaps |= mysqlCapSSL
		var sslReq [32]byte
		binary.LittleEndian.PutUint32(sslReq[0:4], clientCaps)
		binary.LittleEndian.PutUint32(sslReq[4:8], 16<<20)
		sslReq[8] = 45 // utf8mb4_general_ci
		if err := mc.writePacket(sslReq[:]); err != nil {
			_ = rawConn.Close()
			return nil, err
		}
		host, _, _ := net.SplitHostPort(s.Config.Addr)
		tlsConn := tls.Client(rawConn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, fmt.Errorf("mysql TLS handshake: %w", err)
		}
		mc.conn = tlsConn
	}

	if plugin == "" {
		plugin = "mysql_native_password"
	}
	authResp := computeMySQLAuth(plugin, s.Config.Password, scramble)

	// 2. Write HandshakeResponse41
	var resp bytes.Buffer
	var fixed [32]byte
	binary.LittleEndian.PutUint32(fixed[0:4], clientCaps)
	binary.LittleEndian.PutUint32(fixed[4:8], 16<<20)
	fixed[8] = 45 // utf8mb4
	resp.Write(fixed[:])
	resp.WriteString(s.Config.User)
	resp.WriteByte(0)
	resp.WriteByte(byte(len(authResp)))
	resp.Write(authResp)
	if s.Config.Database != "" {
		resp.WriteString(s.Config.Database)
		resp.WriteByte(0)
	}
	resp.WriteString(plugin)
	resp.WriteByte(0)

	if err := mc.writePacket(resp.Bytes()); err != nil {
		_ = mc.conn.Close()
		return nil, err
	}

	// 3. Handle OK, ERR, AuthSwitchRequest (0xfe), or caching_sha2_password fast-auth (0x01)
	for {
		pkt, err := mc.readPacket()
		if err != nil {
			_ = mc.conn.Close()
			return nil, fmt.Errorf("mysql auth response: %w", err)
		}
		if len(pkt) == 0 {
			_ = mc.conn.Close()
			return nil, errors.New("mysql empty auth packet")
		}
		switch pkt[0] {
		case 0x00: // OK
			return mc, nil
		case 0xff: // ERR
			_ = mc.conn.Close()
			return nil, parseMySQLError(pkt)
		case 0xfe: // AuthSwitchRequest: 0xfe + plugin\0 + scramble
			rest := pkt[1:]
			nul := bytes.IndexByte(rest, 0)
			if nul < 0 {
				_ = mc.conn.Close()
				return nil, errors.New("mysql malformed AuthSwitchRequest")
			}
			newPlugin := string(rest[:nul])
			newScramble := bytes.TrimSuffix(rest[nul+1:], []byte{0})
			switchResp := computeMySQLAuth(newPlugin, s.Config.Password, newScramble)
			if err := mc.writePacket(switchResp); err != nil {
				_ = mc.conn.Close()
				return nil, err
			}
		case 0x01: // AuthMoreData (caching_sha2_password)
			if len(pkt) >= 2 && pkt[1] == 0x03 {
				// Fast auth succeeded; next packet is OK (0x00)
				continue
			}
			if len(pkt) >= 2 && pkt[1] == 0x04 {
				// Full auth requested: send null-terminated password (permitted over TLS or local socket)
				if err := mc.writePacket(append([]byte(s.Config.Password), 0)); err != nil {
					_ = mc.conn.Close()
					return nil, err
				}
				continue
			}
			_ = mc.conn.Close()
			return nil, fmt.Errorf("mysql unsupported auth more data 0x%x", pkt)
		default:
			_ = mc.conn.Close()
			return nil, fmt.Errorf("mysql unexpected auth status 0x%02x", pkt[0])
		}
	}
}

func parseMySQLGreeting(pkt []byte) (scramble []byte, plugin string, caps uint32, err error) {
	if len(pkt) < 15 || pkt[0] != 10 {
		return nil, "", 0, fmt.Errorf("unsupported mysql protocol version %v", pkt)
	}
	pos := 1
	// server version C-string
	nul := bytes.IndexByte(pkt[pos:], 0)
	if nul < 0 {
		return nil, "", 0, errors.New("mysql greeting missing server version terminator")
	}
	pos += nul + 1 + 4 // +4 connection_id
	if pos+8+1+2 > len(pkt) {
		return nil, "", 0, errors.New("mysql greeting truncated")
	}
	part1 := pkt[pos : pos+8]
	pos += 8 + 1 // +1 filler
	capsLow := uint32(binary.LittleEndian.Uint16(pkt[pos : pos+2]))
	pos += 2
	if pos+1+2+2+1+10 > len(pkt) {
		return part1, "mysql_native_password", capsLow, nil
	}
	pos += 1 + 2 // charset(1) + status_flags(2)
	capsHigh := uint32(binary.LittleEndian.Uint16(pkt[pos : pos+2]))
	pos += 2
	caps = capsLow | (capsHigh << 16)
	authLen := int(pkt[pos])
	pos += 1 + 10 // +10 reserved
	part2Len := 13
	if authLen-8 > part2Len {
		part2Len = authLen - 8
	}
	if pos+part2Len > len(pkt) {
		part2Len = len(pkt) - pos
	}
	part2 := bytes.TrimRight(pkt[pos:pos+part2Len], "\x00")
	pos += part2Len
	scramble = make([]byte, 0, len(part1)+len(part2))
	scramble = append(scramble, part1...)
	scramble = append(scramble, part2...)
	if len(scramble) > 20 {
		scramble = scramble[:20]
	}
	if (caps&mysqlCapPluginAuth) != 0 && pos < len(pkt) {
		end := bytes.IndexByte(pkt[pos:], 0)
		if end >= 0 {
			plugin = string(pkt[pos : pos+end])
		} else {
			plugin = string(pkt[pos:])
		}
	}
	return scramble, plugin, caps, nil
}

func computeMySQLAuth(plugin, password string, scramble []byte) []byte {
	if password == "" {
		return nil
	}
	switch plugin {
	case "caching_sha2_password":
		// XOR(SHA256(pass), SHA256(SHA256(SHA256(pass)) || scramble))
		h1 := sha256.Sum256([]byte(password))
		h2 := sha256.Sum256(h1[:])
		mac := sha256.New()
		mac.Write(h2[:])
		mac.Write(scramble)
		h3 := mac.Sum(nil)
		out := make([]byte, 32)
		for i := range out {
			out[i] = h1[i] ^ h3[i]
		}
		return out
	default: // mysql_native_password
		// XOR(SHA1(pass), SHA1(scramble || SHA1(SHA1(pass))))
		h1 := sha1.Sum([]byte(password))
		h2 := sha1.Sum(h1[:])
		mac := sha1.New()
		mac.Write(scramble)
		mac.Write(h2[:])
		h3 := mac.Sum(nil)
		out := make([]byte, 20)
		for i := range out {
			out[i] = h1[i] ^ h3[i]
		}
		return out
	}
}

func (c *mysqlConn) query(sql string) ([][]*string, error) {
	c.seq = 0
	cmd := make([]byte, 1+len(sql))
	cmd[0] = 0x03 // COM_QUERY
	copy(cmd[1:], sql)
	if err := c.writePacket(cmd); err != nil {
		return nil, err
	}

	pkt, err := c.readPacket()
	if err != nil {
		return nil, err
	}
	if len(pkt) == 0 {
		return nil, errors.New("mysql empty query response")
	}
	switch pkt[0] {
	case 0x00: // OK packet (no resultset, e.g. SET SESSION ...)
		return nil, nil
	case 0xff: // ERR packet
		return nil, parseMySQLError(pkt)
	}

	colCount, _, err := readLenEncInt(pkt)
	if err != nil {
		return nil, err
	}
	// Read N ColumnDefinition41 packets
	for i := uint64(0); i < colCount; i++ {
		cpkt, err := c.readPacket()
		if err != nil {
			return nil, err
		}
		if len(cpkt) > 0 && cpkt[0] == 0xff {
			return nil, parseMySQLError(cpkt)
		}
	}
	// Read optional intermediate EOF packet (when CLIENT_DEPRECATE_EOF is not set, server sends 0xfe before rows)
	var rows [][]*string
	firstRowChecked := false
	for {
		rpkt, err := c.readPacket()
		if err != nil {
			return nil, err
		}
		if len(rpkt) == 0 {
			continue
		}
		if rpkt[0] == 0xff {
			return nil, parseMySQLError(rpkt)
		}
		if rpkt[0] == 0xfe && len(rpkt) < 9 {
			if !firstRowChecked {
				firstRowChecked = true
				continue // column-definitions EOF marker; rows follow
			}
			break // end-of-rows EOF marker
		}
		firstRowChecked = true
		row, err := decodeMySQLTextRow(rpkt, int(colCount))
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func decodeMySQLTextRow(pkt []byte, colCount int) ([]*string, error) {
	out := make([]*string, colCount)
	pos := 0
	for i := 0; i < colCount; i++ {
		if pos >= len(pkt) {
			return nil, io.ErrUnexpectedEOF
		}
		if pkt[pos] == 0xfb { // NULL
			pos++
			continue
		}
		strLen, n, err := readLenEncInt(pkt[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if pos+int(strLen) > len(pkt) {
			return nil, io.ErrUnexpectedEOF
		}
		s := string(pkt[pos : pos+int(strLen)])
		pos += int(strLen)
		out[i] = &s
	}
	return out, nil
}

func readLenEncInt(b []byte) (uint64, int, error) {
	if len(b) == 0 {
		return 0, 0, io.ErrUnexpectedEOF
	}
	switch b[0] {
	case 0xfc:
		if len(b) < 3 {
			return 0, 0, io.ErrUnexpectedEOF
		}
		return uint64(binary.LittleEndian.Uint16(b[1:3])), 3, nil
	case 0xfd:
		if len(b) < 4 {
			return 0, 0, io.ErrUnexpectedEOF
		}
		return uint64(b[1]) | uint64(b[2])<<8 | uint64(b[3])<<16, 4, nil
	case 0xfe:
		if len(b) < 9 {
			return 0, 0, io.ErrUnexpectedEOF
		}
		return binary.LittleEndian.Uint64(b[1:9]), 9, nil
	default:
		return uint64(b[0]), 1, nil
	}
}

func parseMySQLError(pkt []byte) error {
	if len(pkt) < 3 {
		return errors.New("mysql error")
	}
	code := binary.LittleEndian.Uint16(pkt[1:3])
	msg := pkt[3:]
	if len(msg) >= 6 && msg[0] == '#' {
		msg = msg[6:]
	}
	return fmt.Errorf("mysql error %d: %s", code, string(msg))
}
