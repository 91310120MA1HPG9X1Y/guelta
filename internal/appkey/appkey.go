// Package appkey issues and checks write keys that carry their own app ID, so that a new
// app needs no server configuration.
package appkey

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
)

// MinSecret is the shortest secret accepted, in bytes.
const MinSecret = 32

const prefix = "pk1."

const sigLen = 22 // 128 bits in base64url

// Hyphens and dots are fine in an app ID; quotes and spaces are not.
var appID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func ValidID(app string) bool { return appID.MatchString(app) }

// Issue returns the key of app: always the same one for the same secret.
func Issue(secret, app string) (string, error) {
	if len(secret) < MinSecret {
		return "", fmt.Errorf("the key secret needs at least %d characters", MinSecret)
	}
	if !ValidID(app) {
		return "", fmt.Errorf("%q is not a simple app ID", app)
	}
	return prefix + app + "." + sign(secret, app), nil
}

// Verify returns the app ID in key if the key was issued with secret.
// An empty or short secret accepts nothing.
func Verify(secret, key string) (app string, ok bool) {
	app, sig, ok := split(key)
	if !ok || len(secret) < MinSecret || !hmac.Equal([]byte(sig), []byte(sign(secret, app))) {
		return "", false
	}
	return app, true
}

// Claimed returns the app ID in a key that has the form of an issued one. The signature
// is not checked, so the ID is only what the client says.
func Claimed(key string) (app string, ok bool) {
	app, _, ok = split(key)
	return app, ok
}

func split(key string) (app, sig string, ok bool) {
	rest, ok := strings.CutPrefix(key, prefix)
	dot := strings.LastIndexByte(rest, '.') // the app ID may contain dots, the signature cannot
	if !ok || dot < 0 || !ValidID(rest[:dot]) || len(rest)-dot-1 != sigLen {
		return "", "", false
	}
	return rest[:dot], rest[dot+1:], true
}

func sign(secret, app string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("guelta-key-v1:" + app))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}
