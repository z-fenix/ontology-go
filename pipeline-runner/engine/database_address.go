package engine

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The settings that the address of a connector may have besides host and port. Others lead elsewhere than the host,
// such as hostaddr and socket, or have the client read files of the runner that hold addresses and passwords.
var databaseSettings = map[string][]string{
	"postgres": {"user", "password", "dbname", "application_name", "channel_binding", "client_encoding", "connect_timeout",
		"fallback_application_name", "gssencmode", "keepalives", "keepalives_count", "keepalives_idle", "keepalives_interval",
		"load_balance_hosts", "options", "require_auth", "ssl_max_protocol_version", "ssl_min_protocol_version", "sslcert",
		"sslcertmode", "sslcrl", "sslkey", "sslmode", "sslnegotiation", "sslpassword", "sslrootcert", "sslsni",
		"target_session_attrs", "tcp_user_timeout"},
	"mysql": {"user", "password", "passwd", "database", "db", "compression", "ssl_mode", "ssl_ca", "ssl_capath", "ssl_cert",
		"ssl_cipher", "ssl_crl", "ssl_crlpath", "ssl_key"},
}

var reHostName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// errAddressInvalid comes without its cause, which may quote the password.
var errAddressInvalid = errors.New("the address is invalid")

// relayedAddress returns the address of a database with relays instead of its hosts. relay returns the loopback port
// that leads to a host:port; hosts for which it fails are left out, unless it fails for all. The result has only
// settings that are known, written anew, so that the client of the database cannot read it in another way than the
// runner did.
func relayedAddress(kind, dsn string, relay func(host string) (port string, err error)) (string, error) {
	settings, err := parseDatabaseAddress(kind, dsn)
	if err != nil {
		return "", err
	}
	hosts, err := databaseHosts(kind, settings)
	if err != nil {
		return "", err
	}
	if kind == "mysql" && strings.EqualFold(settings["ssl_mode"], "verify_identity") {
		// The client compares the certificate with the host it connects to, which is the relay.
		return "", errors.New("ssl_mode=verify_identity is not available for a MySQL address that the egress policy applies to")
	}
	for key := range settings {
		if key != "host" && key != "port" && !slices.Contains(databaseSettings[kind], key) {
			return "", fmt.Errorf("the address has a setting other than host, port, %s", strings.Join(databaseSettings[kind], ", "))
		}
	}
	var names, loopback, ports []string
	for _, host := range hosts {
		port, rerr := relay(host)
		if rerr != nil {
			err = rerr
			continue
		}
		name, _, _ := net.SplitHostPort(host)
		names, loopback, ports = append(names, name), append(loopback, "127.0.0.1"), append(ports, port)
	}
	if len(names) == 0 {
		return "", err
	}
	settings["host"], settings["port"] = strings.Join(names, ","), strings.Join(ports, ",")
	if kind == "mysql" {
		settings["host"] = loopback[0]
	} else {
		settings["hostaddr"] = strings.Join(loopback, ",") // and the names for the check of the certificate
	}
	return formatDatabaseAddress(kind, settings), nil
}

// formatDatabaseAddress writes settings as key=value pairs, which parseAddressPairs reads.
func formatDatabaseAddress(kind string, settings map[string]string) string {
	pairs := make([]string, 0, len(settings))
	for key, value := range settings {
		quote := addressQuote(kind)
		value = strings.NewReplacer(`\`, `\\`, quote, `\`+quote).Replace(value)
		pairs = append(pairs, key+"="+quote+value+quote)
	}
	slices.Sort(pairs)
	return strings.Join(pairs, " ")
}

func addressQuote(kind string) string {
	if kind == "mysql" {
		return `"`
	}
	return "'"
}

// databaseHosts returns the hosts of an address as name:port.
func databaseHosts(kind string, settings map[string]string) ([]string, error) {
	defaultPort, names := "5432", strings.Split(settings["host"], ",")
	if kind == "mysql" {
		defaultPort, names = "3306", []string{settings["host"]}
	}
	ports := strings.Split(settings["port"], ",")
	if len(ports) != 1 && len(ports) != len(names) {
		return nil, errAddressInvalid
	}
	hosts := make([]string, len(names))
	for i, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || strings.HasPrefix(name, "@") || strings.Contains(name, "/") {
			return nil, errors.New("the address has to name a host; Unix sockets are not available")
		}
		if _, err := netip.ParseAddr(name); err != nil && !reHostName.MatchString(name) {
			return nil, errAddressInvalid
		}
		port := strings.TrimSpace(ports[min(i, len(ports)-1)])
		if port == "" || port == "0" {
			port = defaultPort
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return nil, errAddressInvalid
		}
		hosts[i] = net.JoinHostPort(name, port)
	}
	return hosts, nil
}

// parseDatabaseAddress reads the address of a database, a URL or key=value pairs, as libpq and the mysql extension
// of DuckDB do.
func parseDatabaseAddress(kind, dsn string) (map[string]string, error) {
	dsn = strings.TrimSpace(dsn)
	scheme, _, isURL := strings.Cut(dsn, "://")
	if !isURL || strings.ContainsAny(scheme, " =") {
		return parseAddressPairs(dsn, kind == "mysql")
	}
	// libpq accepts several hosts, which package url does not.
	start := len(scheme) + len("://")
	end := len(dsn)
	if i := strings.IndexAny(dsn[start:], "/?#"); i >= 0 {
		end = start + i
	}
	start += strings.LastIndex(dsn[start:end], "@") + 1
	u, err := url.Parse(dsn[:start] + "hosts" + dsn[end:])
	if err != nil || u.Fragment != "" || (kind == "mysql") != (scheme == "mysql") ||
		kind != "mysql" && scheme != "postgres" && scheme != "postgresql" {
		return nil, errAddressInvalid
	}
	settings := map[string]string{}
	var names, ports []string
	for _, host := range strings.Split(dsn[start:end], ",") {
		part := url.URL{Host: host}
		if strings.Contains(part.Hostname(), ":") && !strings.HasPrefix(host, "[") {
			return nil, errAddressInvalid // not a port
		}
		names, ports = append(names, part.Hostname()), append(ports, part.Port())
	}
	settings["host"], settings["port"] = strings.Join(names, ","), strings.Join(ports, ",")
	if u.User != nil {
		settings["user"] = u.User.Username()
		if password, ok := u.User.Password(); ok {
			settings["password"] = password
		}
	}
	if database := strings.TrimPrefix(u.Path, "/"); database != "" {
		settings[map[bool]string{true: "database", false: "dbname"}[kind == "mysql"]] = database
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, errAddressInvalid
	}
	for key, values := range query {
		value := values[len(values)-1]
		if kind == "mysql" {
			key = strings.ReplaceAll(key, "-", "_")
		} else if key == "ssl" && value == "true" {
			key, value = "sslmode", "require"
		}
		settings[key] = value
	}
	return settings, nil
}

// parseAddressPairs reads key=value pairs. A value with spaces is in single quotes, for MySQL in double ones; a
// backslash escapes a character, for MySQL only between quotes.
func parseAddressPairs(s string, mysql bool) (map[string]string, error) {
	quote := byte('\'')
	if mysql {
		quote = '"'
	}
	const spaces = " \t\r\n\f\v"
	settings := map[string]string{}
	for s = strings.TrimLeft(s, spaces); s != ""; s = strings.TrimLeft(s, spaces) {
		key, rest, ok := strings.Cut(s, "=")
		if key = strings.TrimRight(key, spaces); !ok || key == "" || strings.ContainsAny(key, spaces) {
			return nil, errAddressInvalid
		}
		s = strings.TrimLeft(rest, spaces)
		quoted := s != "" && s[0] == quote
		if quoted {
			s = s[1:]
		}
		var value strings.Builder
		i := 0
		for ; i < len(s); i++ {
			if quoted && s[i] == quote || !quoted && strings.IndexByte(spaces, s[i]) >= 0 {
				break
			}
			if s[i] == '\\' && (quoted || !mysql) {
				if i++; i == len(s) {
					break
				}
			}
			value.WriteByte(s[i])
		}
		if quoted {
			if i++; i > len(s) {
				return nil, errAddressInvalid // the quote is not closed
			}
		}
		settings[key], s = value.String(), s[min(i, len(s)):]
	}
	return settings, nil
}

// withoutAddress removes the address of a database from an error of DuckDB, which quotes it with the password.
func withoutAddress(err error, kind string, addresses ...string) error {
	if err == nil {
		return nil
	}
	message, _, _ := strings.Cut(err.Error(), "\n\nLINE ") // the statement, which may quote the address in part
	for _, address := range addresses {
		settings, perr := parseDatabaseAddress(kind, address)
		if perr != nil {
			return perr
		}
		for _, secret := range []string{address, settings["password"], settings["passwd"], settings["sslpassword"]} {
			if secret != "" {
				message = strings.ReplaceAll(strings.ReplaceAll(message, escLit(secret), "***"), secret, "***")
			}
		}
	}
	return errors.New(message)
}
