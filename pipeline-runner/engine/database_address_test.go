package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRelayedAddresses(t *testing.T) {
	for _, tc := range []struct{ kind, address, hosts, want string }{
		{"postgres", "postgres://reader:p%40%27w@db.example.com/erp?sslmode=verify-full&connect_timeout=5", "db.example.com:5432",
			`connect_timeout='5' dbname='erp' host='db.example.com' hostaddr='127.0.0.1' password='p@\'w' port='9001' sslmode='verify-full' user='reader'`},
		{"postgres", `host=db.example.com port = 6432 user='a b' password=p\'w\\ dbname=erp`, "db.example.com:6432",
			`dbname='erp' host='db.example.com' hostaddr='127.0.0.1' password='p\'w\\' port='9001' user='a b'`},
		{"postgres", "postgresql://r@one.example.com:1,two.example.com/erp?target_session_attrs=read-only", "one.example.com:1 two.example.com:5432",
			`dbname='erp' host='one.example.com,two.example.com' hostaddr='127.0.0.1,127.0.0.1' port='9001,9002' target_session_attrs='read-only' user='r'`},
		{"postgres", "postgres://r@[2001:db8::1]:5433/erp", "[2001:db8::1]:5433",
			`dbname='erp' host='2001:db8::1' hostaddr='127.0.0.1' port='9001' user='r'`},
		{"postgres", "postgres://r@ignored.example.com/erp?host=db.example.com&port=7&ssl=true", "db.example.com:7",
			`dbname='erp' host='db.example.com' hostaddr='127.0.0.1' port='9001' sslmode='require' user='r'`},
		{"mysql", `host=db.example.com user=reader password=p\w database=erp`, "db.example.com:3306",
			`database="erp" host="127.0.0.1" password="p\\w" port="9001" user="reader"`},
		{"mysql", `host=db.example.com port=0 password="p \"w\"" ssl_mode=verify_ca`, "db.example.com:3306",
			`host="127.0.0.1" password="p \"w\"" port="9001" ssl_mode="verify_ca"`},
		{"mysql", "mysql://reader:p%40w@db.example.com:3307/erp?ssl-mode=required", "db.example.com:3307",
			`database="erp" host="127.0.0.1" password="p@w" port="9001" ssl_mode="required" user="reader"`},
	} {
		var hosts []string
		got, err := relayedAddress(tc.kind, tc.address, func(host string) (string, error) {
			hosts = append(hosts, host)
			return fmt.Sprint(9000 + len(hosts)), nil
		})
		if err != nil || got != tc.want || strings.Join(hosts, " ") != tc.hosts {
			t.Errorf("%s\n got %s, %v (hosts %v)\nwant %s (hosts %s)", tc.address, got, err, hosts, tc.want, tc.hosts)
		}
	}
}

// What cannot be led through a relay is refused, in words that do not repeat the address.
func TestAddressesThatDoNotNameTheirHostAreRefused(t *testing.T) {
	for _, tc := range []struct{ kind, address string }{
		{"postgres", "dbname=erp password=hush"},
		{"postgres", "postgres:///erp?password=hush"},
		{"postgres", "host=/var/run/postgresql password=hush"},
		{"postgres", "host=@socket password=hush"},
		{"postgres", "host=one.example.com, password=hush"},
		{"postgres", "host=one.example.com hostaddr=10.0.0.1 password=hush"},
		{"postgres", "service=hush"},
		{"postgres", "host=one.example.com passfile=/hush"},
		{"postgres", "host=one.example.com port=1,2 password=hush"},
		{"postgres", "host=one.example.com port=hush"},
		{"postgres", "host=one.example.com password='hush"},
		{"postgres", "host=one.example.com hush"},
		{"postgres", "postgres://u:hu/sh@one.example.com/erp"},
		{"postgres", "postgres://u:hush@%2Fvar%2Frun/erp"},
		{"postgres", "host=one.example.com#hush"},
		{"postgres", "mysql://u:hush@one.example.com/erp"},
		{"mysql", "user=u password=hush"},
		{"mysql", "host=one.example.com socket=/hush"},
		{"mysql", "u:hush@tcp(one.example.com:3306)/erp"},
		{"mysql", "host=one.example.com ssl_mode=VERIFY_IDENTITY password=hush"},
	} {
		got, err := relayedAddress(tc.kind, tc.address, func(string) (string, error) { return "9001", nil })
		if err == nil || strings.Contains(err.Error(), "hush") {
			t.Errorf("%s %q: %q, %v; want an error without the address", tc.kind, tc.address, got, err)
		}
	}
}

func TestDatabaseErrorsDoNotContainTheAddress(t *testing.T) {
	const address = "postgres://reader:it%27s@db.example.com/erp"
	err := withoutAddress(errors.New(`Unable to connect to Postgres at "`+address+`": password authentication failed for "reader"`+
		"\n\nLINE 1: ATTACH 'postgres://reader:it%27s@db"), "postgres", address)
	if want := `Unable to connect to Postgres at "***": password authentication failed for "reader"`; err.Error() != want {
		t.Errorf("got %q, want %q", err, want)
	}
	if err := withoutAddress(errors.New(`invalid port number: "hu"`), "postgres", "postgres://u:hu/sh@db.example.com/erp"); strings.Contains(err.Error(), "hu") {
		t.Errorf("malformed address: %v", err)
	}
	if err := withoutAddress(nil, "postgres", address); err != nil {
		t.Errorf("no error: %v", err)
	}
}
