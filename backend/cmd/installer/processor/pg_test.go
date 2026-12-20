package processor

import (
	"database/sql"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPg_ResetAdminPassword_ReplacesThePasswordAndEndsSessionsWhereTracked(t *testing.T) {
	for _, tc := range []struct {
		name        string
		generations bool
	}{
		{"a stack with session generations", true},
		{"a stack older than session generations", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite3", ":memory:")
			require.NoError(t, err)
			defer db.Close()
			db.SetMaxOpenConns(1)

			schema := `CREATE TABLE users (id INTEGER PRIMARY KEY, mail TEXT NOT NULL, password TEXT, status TEXT NOT NULL`
			if tc.generations {
				schema += `, session_generation INTEGER NOT NULL DEFAULT 1`
			}
			_, err = db.Exec(schema + `)`)
			require.NoError(t, err)
			_, err = db.Exec(`INSERT INTO users (mail, password, status) VALUES (?, 'old', 'blocked'), ('other@pentagi.com', 'x', 'active')`,
				AdminEmail)
			require.NoError(t, err)

			rows, err := resetAdminPassword(t.Context(), db, "new-hash")
			require.NoError(t, err)
			assert.EqualValues(t, 1, rows)

			var password, status string
			require.NoError(t, db.QueryRow(`SELECT password, status FROM users WHERE mail = ?`, AdminEmail).
				Scan(&password, &status))
			assert.Equal(t, "new-hash", password)
			assert.Equal(t, "active", status)
			if !tc.generations {
				return
			}

			var admin, other int
			require.NoError(t, db.QueryRow(`SELECT session_generation FROM users WHERE mail = ?`, AdminEmail).Scan(&admin))
			require.NoError(t, db.QueryRow(`SELECT session_generation FROM users WHERE mail = 'other@pentagi.com'`).Scan(&other))
			assert.Equal(t, 2, admin, "a cookie issued before the reset, which is why the reset is run, must stop working")
			assert.Equal(t, 1, other)
		})
	}
}

func TestPg_PerformPasswordReset_RefusesWhatThePolicyRefuses(t *testing.T) {
	for _, tc := range []struct {
		label, password string
		want            error
	}{
		{"short and plain", "admin", errPasswordTooWeak},
		{"eight characters without every class", "abcdefgh", errPasswordTooWeak},
		{"fifteen characters without every class", strings.Repeat("a", 15), errPasswordTooWeak},
		{"longer than bcrypt hashes", strings.Repeat("a", 73), errPasswordTooLong},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := processorHarnessWith(t, func(c *mockCheckConfig) { c.PentagiRunning = true })
			// A role no database has, so a missing refusal fails at login instead of writing.
			require.NoError(t, h.p.state.SetVar(EnvPostgreSQLUser, "pagi-policy-test-no-such-role"))
			require.NoError(t, h.p.state.SetVar(EnvPostgreSQLPassword, "not-a-password-of-any-database"))

			err := h.p.ResetPassword(t.Context(), ProductStackPentagi, WithPasswordValue(tc.password))
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestPg_CheckPasswordPolicy_LetsThroughWhatThePolicyAccepts(t *testing.T) {
	for _, pw := range []string{
		strings.Repeat("a", 16),
		"Abcdef1!",
		strings.Repeat("a", 72),
	} {
		require.NoError(t, checkPasswordPolicy(pw), pw)
	}
}

func TestPg_DatabaseConfig_ReachesTheAddressPgvectorPublishesWithTheFileCredentials(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		vars                         map[string]string
		host, user, password, dbName string
		tenant                       string
		refusal                      string
	}{
		{name: "nothing set",
			host: "127.0.0.1:5432", user: "postgres", password: "postgres", dbName: "pentagidb"},
		{name: "published on every IPv4 interface",
			vars: map[string]string{EnvPostgreSQLListenIP: "0.0.0.0", EnvPostgreSQLPort: "15432"},
			host: "127.0.0.1:15432", user: "postgres", password: "postgres", dbName: "pentagidb"},
		{name: "published on every IPv6 interface",
			vars: map[string]string{EnvPostgreSQLListenIP: "::"},
			host: "[::1]:5432", user: "postgres", password: "postgres", dbName: "pentagidb"},
		{name: "published on every IPv6 interface, in brackets",
			vars: map[string]string{EnvPostgreSQLListenIP: "[::]"},
			host: "[::1]:5432", user: "postgres", password: "postgres", dbName: "pentagidb"},
		{name: "published on one IPv6 address",
			vars: map[string]string{EnvPostgreSQLListenIP: "fd00::5"},
			host: "[fd00::5]:5432", user: "postgres", password: "postgres", dbName: "pentagidb"},
		{name: "values quoted in the file",
			vars: map[string]string{
				EnvPostgreSQLListenIP: `"192.0.2.10"`, EnvPostgreSQLPort: `'5433'`, EnvPostgreSQLUser: `"pentagi"`,
				EnvPostgreSQLPassword: `'secret'`, EnvPostgreSQLDatabase: `"pentagi_db"`, "TENANT_ID": `"acme"`,
			},
			host: "192.0.2.10:5433", user: "pentagi", password: "secret", dbName: "pentagi_db", tenant: "acme"},
		{name: "a password with the metacharacters of a URL",
			vars: map[string]string{EnvPostgreSQLPassword: "p@ss w/rd#?%:"},
			host: "127.0.0.1:5432", user: "postgres", password: "p@ss w/rd#?%:", dbName: "pentagidb"},
		{name: "a TENANT_ID the server refuses",
			vars:    map[string]string{"TENANT_ID": "Acme-1"},
			refusal: `invalid TENANT_ID "Acme-1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := processorHarnessWith(t, nil)
			for name, value := range tc.vars {
				require.NoError(t, h.p.state.SetVar(name, value))
			}

			cfg, address, dbName, err := h.p.databaseConfig()
			if tc.refusal != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.refusal)
				return
			}
			require.NoError(t, err)
			dsn, err := url.Parse(cfg.DatabaseURL)
			require.NoError(t, err)
			password, _ := dsn.User.Password()
			assert.Equal(t, map[string]string{
				"scheme": "postgres", "host": tc.host, "user": tc.user, "password": tc.password,
				"path": "/" + tc.dbName, "query": "sslmode=disable&connect_timeout=5",
			}, map[string]string{
				"scheme": dsn.Scheme, "host": dsn.Host, "user": dsn.User.Username(), "password": password,
				"path": dsn.Path, "query": dsn.RawQuery,
			})
			assert.Equal(t, tc.host, address)
			assert.Equal(t, tc.dbName, dbName)
			assert.Equal(t, tc.tenant, cfg.TenantID)
		})
	}
}

func TestPg_ResetPassword_GivesUpOnADatabaseThatAcceptsAndNeverAnswers(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	go func() {
		var held []net.Conn
		defer func() {
			for _, conn := range held {
				conn.Close()
			}
		}()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			held = append(held, conn)
		}
	}()

	h := processorHarnessWith(t, func(c *mockCheckConfig) { c.PentagiRunning = true })
	require.NoError(t, h.p.state.SetVar(EnvPostgreSQLPort, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)))
	// A role no database has, so a reset that misses the listener fails at login instead of writing.
	require.NoError(t, h.p.state.SetVar(EnvPostgreSQLUser, "pagi-timeout-test-no-such-role"))
	require.NoError(t, h.p.state.SetVar(EnvPostgreSQLPassword, "not-a-password-of-any-database"))

	answered := make(chan error, 1)
	go func() {
		answered <- h.p.ResetPassword(t.Context(), ProductStackPentagi, WithPasswordValue("Abcdef1!"))
	}()
	select {
	case err := <-answered:
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	case <-time.After(30 * time.Second):
		t.Fatal("the reset against a database that accepts and never answers did not return within 30 s")
	}
}
