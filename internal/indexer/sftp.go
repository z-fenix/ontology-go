package indexer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ErrMissingHostKeyFingerprint is returned when an SFTP connector does not declare an expected SSH host key fingerprint.
var ErrMissingHostKeyFingerprint = errors.New("sftp connector requires hostKeyFingerprint (SHA256:...)")

// ErrHostKeyFingerprintMismatch is returned when the remote SSH server's host key does not match the pinned fingerprint.
var ErrHostKeyFingerprintMismatch = errors.New("sftp host key fingerprint mismatch")

// SFTPConfig holds connection details and strict MITM-resistant host key verification settings
// for reading CSV and Parquet files over SSH/SFTP.
type SFTPConfig struct {
	Address            string `json:"address,omitempty"`
	Host               string `json:"host,omitempty"`
	Port               int    `json:"port,omitempty"`
	User               string `json:"user"`
	Password           string `json:"password,omitempty"`
	PrivateKeyPEM      string `json:"privateKey,omitempty"`
	HostKeyFingerprint string `json:"hostKeyFingerprint"`
	RemotePath         string `json:"remotePath,omitempty"`
	MaxFileBytes       int64  `json:"maxFileBytes,omitempty"`
	Dial               pgconn.DialFunc
}

// ParseSFTPConfig parses either a URL ("sftp://user:pass@host:22/remote/path?hostKeyFingerprint=SHA256:...")
// or a JSON secret object and merges defaults declared on the ontology Connector spec.
func ParseSFTPConfig(address string, conn spec.Connector) (SFTPConfig, error) {
	raw := strings.TrimSpace(address)
	if raw == "" {
		return SFTPConfig{}, ErrInvalidAddress
	}
	var cfg SFTPConfig
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return SFTPConfig{}, fmt.Errorf("%w: invalid sftp secret JSON", ErrInvalidAddress)
		}
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "sftp" {
			return SFTPConfig{}, fmt.Errorf("%w: expected sftp:// URL or JSON object", ErrInvalidAddress)
		}
		if u.User != nil {
			cfg.User = u.User.Username()
			if pass, ok := u.User.Password(); ok {
				cfg.Password = pass
			}
		}
		if u.Host != "" {
			cfg.Address = u.Host
		}
		if p := strings.TrimSpace(u.Path); p != "" && p != "/" {
			cfg.RemotePath = p
		}
		if fp := strings.TrimSpace(u.Query().Get("hostKeyFingerprint")); fp != "" {
			cfg.HostKeyFingerprint = fp
		}
		if pk := strings.TrimSpace(u.Query().Get("privateKey")); pk != "" {
			cfg.PrivateKeyPEM = pk
		}
	}

	cfg.Host = cmp.Or(strings.TrimSpace(cfg.Host), strings.TrimSpace(conn.Host))
	if cfg.Port <= 0 {
		cfg.Port = conn.Port
	}
	if cfg.Address == "" && cfg.Host != "" {
		port := cfg.Port
		if port <= 0 {
			port = 22
		}
		cfg.Address = net.JoinHostPort(cfg.Host, strconv.Itoa(port))
	} else if cfg.Address != "" {
		if _, _, err := net.SplitHostPort(cfg.Address); err != nil {
			port := cfg.Port
			if port <= 0 {
				port = 22
			}
			cfg.Address = net.JoinHostPort(strings.Trim(cfg.Address, "[]"), strconv.Itoa(port))
		}
	}
	cfg.RemotePath = cmp.Or(strings.TrimSpace(cfg.RemotePath), strings.TrimSpace(conn.RemotePath))
	cfg.HostKeyFingerprint = cmp.Or(strings.TrimSpace(cfg.HostKeyFingerprint), strings.TrimSpace(conn.HostKeyFingerprint))

	if cfg.Address == "" || cfg.User == "" {
		return SFTPConfig{}, fmt.Errorf("%w: sftp address and user are required", ErrInvalidAddress)
	}
	if cfg.Password == "" && strings.TrimSpace(cfg.PrivateKeyPEM) == "" {
		return SFTPConfig{}, fmt.Errorf("%w: sftp requires password or privateKey", ErrInvalidAddress)
	}
	if err := validateHostKeyFingerprintFormat(cfg.HostKeyFingerprint); err != nil {
		return SFTPConfig{}, err
	}
	return cfg, nil
}

func validateHostKeyFingerprintFormat(fp string) error {
	fp = strings.TrimSpace(fp)
	if fp == "" {
		return ErrMissingHostKeyFingerprint
	}
	if !strings.HasPrefix(fp, "SHA256:") || len(fp) < 20 {
		return fmt.Errorf("%w: expected SHA256:<base64>", ErrMissingHostKeyFingerprint)
	}
	return nil
}

// VerifySSHHostKeyFingerprint builds an ssh.HostKeyCallback that strictly pins the remote server's
// SHA-256 public key fingerprint to prevent MITM attacks.
func VerifySSHHostKeyFingerprint(expected string) (ssh.HostKeyCallback, error) {
	if err := validateHostKeyFingerprintFormat(expected); err != nil {
		return nil, err
	}
	want := strings.TrimSpace(expected)
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		got := ssh.FingerprintSHA256(key)
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			return fmt.Errorf("%w: got %s, want %s", ErrHostKeyFingerprintMismatch, got, want)
		}
		return nil
	}, nil
}

// SFTPSource reads CSV and Apache Parquet files over pure-Go SSH/SFTP with mandatory host key pinning.
type SFTPSource struct {
	Config SFTPConfig
}

// NewSFTPSource validates cfg and returns an SFTPSource.
func NewSFTPSource(cfg SFTPConfig) (*SFTPSource, error) {
	if err := validateHostKeyFingerprintFormat(cfg.HostKeyFingerprint); err != nil {
		return nil, err
	}
	if cfg.Address == "" || cfg.User == "" {
		return nil, fmt.Errorf("%w: sftp address and user are required", ErrInvalidAddress)
	}
	if cfg.Password == "" && strings.TrimSpace(cfg.PrivateKeyPEM) == "" {
		return nil, fmt.Errorf("%w: sftp requires password or privateKey", ErrInvalidAddress)
	}
	return &SFTPSource{Config: cfg}, nil
}

func (s *SFTPSource) maxBytes() int64 {
	if s.Config.MaxFileBytes > 0 {
		return s.Config.MaxFileBytes
	}
	return 128 << 20 // 128 MiB per remote file
}

func (s *SFTPSource) openClient(ctx context.Context) (*sftp.Client, func(), error) {
	hostKeyCB, err := VerifySSHHostKeyFingerprint(s.Config.HostKeyFingerprint)
	if err != nil {
		return nil, nil, err
	}
	var authMethods []ssh.AuthMethod
	if keyPEM := strings.TrimSpace(s.Config.PrivateKeyPEM); keyPEM != "" {
		signer, perr := ssh.ParsePrivateKey([]byte(keyPEM))
		if perr != nil {
			return nil, nil, fmt.Errorf("parse sftp private key: %w", perr)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if s.Config.Password != "" {
		authMethods = append(authMethods, ssh.Password(s.Config.Password))
	}
	sshCfg := &ssh.ClientConfig{
		User:            s.Config.User,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCB,
		Timeout:         sourceDialTimeout,
	}
	dialFn := s.Config.Dial
	if dialFn == nil {
		d := &net.Dialer{Timeout: sourceDialTimeout}
		dialFn = d.DialContext
	}
	conn, err := dialFn(ctx, "tcp", s.Config.Address)
	if err != nil {
		return nil, nil, fmt.Errorf("sftp dial %s: %w", s.Config.Address, err)
	}
	// Honor ctx cancellation during SSH handshake.
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()
	c, chans, reqs, err := ssh.NewClientConn(conn, s.Config.Address, sshCfg)
	close(stopWatch)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("sftp ssh handshake %s: %w", s.Config.Address, err)
	}
	sshClient := ssh.NewClient(c, chans, reqs)
	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		_ = sshClient.Close()
		return nil, nil, fmt.Errorf("sftp subsystem %s: %w", s.Config.Address, err)
	}
	cleanup := func() {
		_ = sftpClient.Close()
		_ = sshClient.Close()
	}
	return sftpClient, cleanup, nil
}

type sftpFileEntry struct {
	fullPath string
	modTime  time.Time
	size     int64
}

func (s *SFTPSource) resolveFiles(client *sftp.Client, table string) ([]sftpFileEntry, error) {
	tbl := strings.TrimPrefix(strings.TrimSpace(table), "public.")
	tbl = strings.Trim(tbl, "/")
	base := strings.TrimRight(strings.TrimSpace(s.Config.RemotePath), "/")
	target := tbl
	if base != "" {
		if tbl != "" {
			target = base + "/" + tbl
		} else {
			target = base
		}
	}
	if target == "" {
		target = "."
	}

	var entries []sftpFileEntry
	addIfSupported := func(p string, mod time.Time, sz int64) {
		low := strings.ToLower(p)
		if strings.HasSuffix(low, ".csv") || strings.HasSuffix(low, ".parquet") {
			entries = append(entries, sftpFileEntry{fullPath: p, modTime: mod.UTC(), size: sz})
		}
	}

	if fi, err := client.Stat(target); err == nil {
		if fi.IsDir() {
			list, lerr := client.ReadDir(target)
			if lerr != nil {
				return nil, fmt.Errorf("sftp readdir %q: %w", target, lerr)
			}
			for _, item := range list {
				if item.IsDir() {
					continue
				}
				addIfSupported(path.Join(target, item.Name()), item.ModTime(), item.Size())
			}
		} else {
			addIfSupported(target, fi.ModTime(), fi.Size())
		}
	} else {
		// Check exact <target>.parquet or <target>.csv single-file bindings.
		for _, ext := range []string{".parquet", ".csv"} {
			if fi, serr := client.Stat(target + ext); serr == nil && !fi.IsDir() {
				addIfSupported(target+ext, fi.ModTime(), fi.Size())
			}
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("sftp path %q not found: %w", target, err)
		}
	}

	// Deterministic incremental ordering: oldest modification time first, then lexicographical name.
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].modTime.Equal(entries[j].modTime) {
			return entries[i].modTime.Before(entries[j].modTime)
		}
		return entries[i].fullPath < entries[j].fullPath
	})
	return entries, nil
}

type sftpRecordBatch struct {
	modTime time.Time
	rows    []map[string]any
}

func (s *SFTPSource) loadTableBatches(ctx context.Context, table string, wantCols []string) ([]sftpRecordBatch, error) {
	client, cleanup, err := s.openClient(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	files, err := s.resolveFiles(client, table)
	if err != nil {
		return nil, err
	}
	batches := make([]sftpRecordBatch, 0, len(files))
	for _, entry := range files {
		rows, err := s.readFile(ctx, client, entry.fullPath, wantCols)
		if err != nil {
			return nil, err
		}
		batches = append(batches, sftpRecordBatch{modTime: entry.modTime, rows: rows})
	}
	return batches, nil
}

func (s *SFTPSource) readFile(ctx context.Context, client *sftp.Client, name string, wantCols []string) ([]map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := client.Open(name)
	if err != nil {
		return nil, fmt.Errorf("sftp open %q: %w", name, err)
	}
	limit := s.maxBytes()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("sftp read %q: %w", name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("sftp file %q exceeds maxBytes %d", name, limit)
	}
	decode := ReadCSVBytes
	if strings.HasSuffix(strings.ToLower(name), ".parquet") {
		decode = ReadParquetBytes
	}
	rows, err := decode(data, wantCols)
	if err != nil {
		return nil, fmt.Errorf("decode sftp file %q: %w", name, err)
	}
	return rows, nil
}

func (s *SFTPSource) loadPlanRows(ctx context.Context, p *sourcePlan) ([]objstore.SourceRow, error) {
	batches, err := s.loadTableBatches(ctx, p.table, p.fileColumns())
	if err != nil {
		return nil, err
	}
	return sftpPlanRows(p, batches...)
}

// sftpPlanRows returns one row for each object: the latest by its timestamp, or else by the modification time of its file.
func sftpPlanRows(p *sourcePlan, batches ...sftpRecordBatch) ([]objstore.SourceRow, error) {
	byPK := make(map[string]objstore.SourceRow)
	for _, batch := range batches {
		for _, rec := range batch.rows {
			ts := batch.modTime
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			if p.tsCol != "" && rec[p.tsCol] != nil && fmt.Sprint(rec[p.tsCol]) != "" {
				tv, err := normalize(spec.TTimestamp, rec[p.tsCol])
				if err != nil {
					return nil, fmt.Errorf("sftp column %s: %w", p.tsCol, err)
				}
				ts = tv.(time.Time)
			}
			sr, err := rowFromColumns(p, rec, ts)
			if err != nil {
				return nil, err
			}
			if prev, exists := byPK[sr.PK]; !exists || !sr.TS.Before(prev.TS) {
				byPK[sr.PK] = sr
			}
		}
	}
	out := make([]objstore.SourceRow, 0, len(byPK))
	for _, sr := range byPK {
		out = append(out, sr)
	}
	return out, nil
}

// ReadChanges reads SFTP CSV/Parquet rows newer than (afterTS, afterPK) sorted by (TS, PK).
func (s *SFTPSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.loadPlanRows(ctx, p)
	if err != nil {
		return nil, err
	}
	var filtered []objstore.SourceRow
	for _, r := range rows {
		if afterTS != nil {
			if r.TS.Before(*afterTS) || (r.TS.Equal(*afterTS) && r.PK <= afterPK) {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if !filtered[i].TS.Equal(filtered[j].TS) {
			return filtered[i].TS.Before(filtered[j].TS)
		}
		return filtered[i].PK < filtered[j].PK
	})
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, nil
}

// ReadPage reads one page of a full SFTP snapshot ordered by PK.
func (s *SFTPSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.loadPlanRows(ctx, p)
	if err != nil {
		return nil, err
	}
	var filtered []objstore.SourceRow
	for _, r := range rows {
		if r.PK > afterPK {
			filtered = append(filtered, r)
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].PK < filtered[j].PK })
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, nil
}

// ReadLinks reads every CSV/Parquet row of a join table over SFTP that names both ends of a link.
func (s *SFTPSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	want := []string{p.FromColumn, p.ToColumn}
	for _, c := range p.columns {
		want = append(want, c.col)
	}
	batches, err := s.loadTableBatches(ctx, p.Table, want)
	if err != nil {
		return nil, err
	}
	var recs []map[string]any
	for _, b := range batches {
		recs = append(recs, b.rows...)
	}
	for _, col := range want {
		if len(recs) > 0 && !slices.ContainsFunc(recs, func(r map[string]any) bool { _, ok := r[col]; return ok }) {
			return nil, fmt.Errorf("read %s: no sftp file has a column %q", p.Table, col)
		}
	}
	var out []objstore.LinkRow
	for _, rec := range recs {
		f, t := rec[p.FromColumn], rec[p.ToColumn]
		if f == nil || t == nil {
			continue
		}
		vals := make([]any, len(p.columns))
		for i, c := range p.columns {
			vals[i] = rec[c.col]
		}
		r, err := p.row(fmt.Sprint(f), fmt.Sprint(t), vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// openFiles keeps a connection open until the set is closed.
func (s *SFTPSource) openFiles(ctx context.Context, p *sourcePlan) (*fileSet, error) {
	client, cleanup, err := s.openClient(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := s.resolveFiles(client, p.table)
	if err != nil {
		cleanup()
		return nil, err
	}
	modTimes := make(map[string]time.Time, len(entries))
	set := &fileSet{
		close: cleanup,
		stream: func(ctx context.Context, f *sourceFile, batchSize int, onBatch func([]objstore.SourceRow) error) error {
			return s.streamFile(ctx, client, f.key, p.fileColumns(), batchSize, func(recs []map[string]any) error {
				rows, err := sftpPlanRows(p, sftpRecordBatch{modTime: modTimes[f.key], rows: recs})
				if err != nil {
					return err
				}
				return onBatch(rows)
			})
		},
		load: func(ctx context.Context, f sourceFile) ([]objstore.SourceRow, error) {
			recs, err := s.readFile(ctx, client, f.key, p.fileColumns())
			if err != nil {
				return nil, err
			}
			return sftpPlanRows(p, sftpRecordBatch{modTime: modTimes[f.key], rows: recs})
		},
	}
	for _, e := range entries {
		modTimes[e.fullPath] = e.modTime
		version := e.modTime.Format(time.RFC3339Nano)
		set.files = append(set.files, sourceFile{key: e.fullPath, size: e.size, fingerprint: fileFingerprint(p, e.size, version)})
	}
	return set, nil
}

// rowsAreDated is always true: a row without a timestamp is as old as its file.
func (s *SFTPSource) rowsAreDated(*sourcePlan) bool { return true }

func (s *SFTPSource) streamFile(ctx context.Context, client *sftp.Client, name string, wantCols []string, batchSize int, onBatch func([]map[string]any) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := client.Open(name)
	if err != nil {
		return fmt.Errorf("sftp open %q: %w", name, err)
	}
	limit := s.maxBytes()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("sftp read %q: %w", name, err)
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("sftp file %q exceeds maxBytes %d", name, limit)
	}
	if strings.HasSuffix(strings.ToLower(name), ".parquet") {
		if err := StreamParquetBytes(data, wantCols, batchSize, onBatch); err != nil {
			return fmt.Errorf("decode sftp file %q: %w", name, err)
		}
		return nil
	}
	if err := StreamCSVBytes(data, wantCols, batchSize, onBatch); err != nil {
		return fmt.Errorf("decode sftp file %q: %w", name, err)
	}
	return nil
}

// StreamCSVBytes decodes a UTF-8 (with optional BOM) CSV payload in bounded chunks of batchSize row maps.
func StreamCSVBytes(data []byte, wantCols []string, batchSize int, onBatch func([]map[string]any) error) error {
	if batchSize <= 0 {
		batchSize = 5000
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read csv header: %w", err)
	}
	for i := range header {
		header[i] = strings.TrimSpace(header[i])
	}
	var want map[string]bool
	if len(wantCols) > 0 {
		want = make(map[string]bool, len(wantCols))
		for _, c := range wantCols {
			want[c] = true
		}
	}
	buf := make([]map[string]any, 0, min(batchSize, 1024))
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read csv row: %w", err)
		}
		row := make(map[string]any, len(header))
		for i, col := range header {
			if col == "" {
				continue
			}
			if want != nil && !want[col] {
				continue
			}
			if i >= len(rec) || rec[i] == "" {
				row[col] = nil
			} else {
				row[col] = rec[i]
			}
		}
		buf = append(buf, row)
		if len(buf) >= batchSize {
			if err := onBatch(buf); err != nil {
				return err
			}
			buf = buf[:0]
		}
	}
	if len(buf) > 0 {
		return onBatch(buf)
	}
	return nil
}

// ReadCSVBytes decodes a UTF-8 (with optional BOM) CSV payload into row maps, projecting only
// wantCols when non-empty. Empty CSV cells map to nil so optional numeric/boolean/date columns decode cleanly.
func ReadCSVBytes(data []byte, wantCols []string) ([]map[string]any, error) {
	var out []map[string]any
	err := StreamCSVBytes(data, wantCols, 5000, func(batch []map[string]any) error {
		out = append(out, batch...)
		return nil
	})
	return out, err
}
