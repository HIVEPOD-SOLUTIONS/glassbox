package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// EnvDatabaseURL is the name used for the database connection string.
const EnvDatabaseURL = "DATABASE_URL"

// DatabaseURL resolves DATABASE_URL. In development it is the environment variable, unchanged. With
// the provider, DATABASE_URL_SECRET_ID names either a string secret holding a connection URL or an
// RDS-style JSON secret with keys host, username, password, dbname and optionally port (default
// 5432) and sslmode, which is assembled into postgres://user:password@host:port/dbname.
func (r *Resolver) DatabaseURL(ctx context.Context) (*Source, error) {
	return r.resolve(ctx, EnvDatabaseURL, true, databaseURLFromSecret)
}

func databaseURLFromSecret(raw string) (string, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "", errors.New("the secret is empty")
	}
	if !strings.HasPrefix(t, "{") {
		return t, nil
	}
	return AssembleDatabaseURL(t)
}

// AssembleDatabaseURL builds a connection URL from an RDS-style JSON secret. Errors name the
// missing or malformed keys only, never their values.
func AssembleDatabaseURL(jsonSecret string) (string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(jsonSecret), &m); err != nil {
		return "", errors.New("the secret looks like JSON but is not valid JSON")
	}
	str := func(k string) (string, bool) {
		switch v := m[k].(type) {
		case string:
			return strings.TrimSpace(v), true
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64), true
		}
		return "", false
	}
	var missing []string
	get := func(k string) string {
		v, ok := str(k)
		if !ok || v == "" {
			missing = append(missing, k)
		}
		return v
	}
	host, user, pass, db := get("host"), get("username"), get("password"), get("dbname")
	if len(missing) > 0 {
		return "", fmt.Errorf("the JSON secret is missing key(s): %s (need host, username, password, dbname; port and sslmode are optional)", strings.Join(missing, ", "))
	}
	port, ok := str("port")
	if !ok || port == "" {
		port = "5432"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", errors.New("the JSON secret's port is not a valid port number")
	}
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, pass), Host: host + ":" + port, Path: "/" + db}
	if ssl, ok := str("sslmode"); ok && ssl != "" {
		u.RawQuery = url.Values{"sslmode": {ssl}}.Encode()
	}
	return u.String(), nil
}
