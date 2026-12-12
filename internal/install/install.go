// Package install derives and validates the per-app names used by Compose.
package install

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}[a-z0-9]$`)

// Names holds every resource name derived from the app ID.
type Names struct {
	AppID      string
	Project    string
	PGVolume   string
	DataVolume string
	KeyVolume  string
	CookieName string
	ImportDir  string // host path, relative to the compose file
	Origin     string
	Port       int
	DBPassword string
}

// Derive validates the inputs and returns the derived names.
func Derive(appID string, port int, origin string) (Names, error) {
	if !idPattern.MatchString(appID) || strings.Contains(appID, "--") {
		return Names{}, errors.New("app ID must be 3-32 characters: lowercase letters, digits and single hyphens, starting with a letter")
	}
	if port < 1024 || port > 65535 {
		return Names{}, errors.New("port must be between 1024 and 65535")
	}
	if err := ValidateOrigin(origin); err != nil {
		return Names{}, err
	}
	return Names{
		AppID:      appID,
		Project:    "arbeiter-" + appID,
		PGVolume:   "arbeiter-" + appID + "-pgdata",
		DataVolume: "arbeiter-" + appID + "-data",
		KeyVolume:  "arbeiter-" + appID + "-key",
		CookieName: "arb_" + strings.ReplaceAll(appID, "-", "_") + "_session",
		ImportDir:  "./definitions/" + appID,
		Origin:     origin,
		Port:       port,
	}, nil
}

// ValidateOrigin accepts only scheme://host[:port] with no path, query or userinfo.
func ValidateOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil {
		return fmt.Errorf("origin is not a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("origin scheme must be http or https")
	}
	if u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("origin must be scheme://hostname[:port] with no path, query or credentials")
	}
	if ps := u.Port(); ps != "" {
		if n, err := strconv.Atoi(ps); err != nil || n < 1 || n > 65535 {
			return errors.New("origin port must be between 1 and 65535")
		}
	}
	if (u.Scheme == "http" && u.Port() == "80") || (u.Scheme == "https" && u.Port() == "443") {
		// A browser omits a default port from its Origin header, so this value would never match.
		return errors.New("origin must not spell out the default port: use http://host or https://host")
	}
	if origin != u.Scheme+"://"+u.Host {
		return errors.New("origin must be lowercase scheme://hostname[:port] without a trailing slash")
	}
	return nil
}

// NewPassword returns a 256-bit random hex string.
func NewPassword() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Env renders the .env file consumed by compose.yaml.
func (n Names) Env() string {
	return fmt.Sprintf(`COMPOSE_PROJECT_NAME=%s
APP_ID=%s
APP_PORT=%d
APP_PUBLIC_ORIGIN=%s
APP_COOKIE_NAME=%s
APP_IMPORT_DIR=%s
PG_VOLUME=%s
DATA_VOLUME=%s
KEY_VOLUME=%s
POSTGRES_PASSWORD=%s
`, n.Project, n.AppID, n.Port, n.Origin, n.CookieName, n.ImportDir, n.PGVolume, n.DataVolume, n.KeyVolume, n.DBPassword)
}

// Summary is the text shown to the developer before startup.
func (n Names) Summary() string {
	return fmt.Sprintf(`App ID:           %s
Public origin:    %s
Host port:        127.0.0.1:%d
Compose project:  %s
PostgreSQL vol:   %s
Runtime data vol: %s
Key volume:       %s
Cookie name:      %s
Import directory: %s
`, n.AppID, n.Origin, n.Port, n.Project, n.PGVolume, n.DataVolume, n.KeyVolume, n.CookieName, n.ImportDir)
}
