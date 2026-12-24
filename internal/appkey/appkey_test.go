package appkey

import (
	"strings"
	"testing"
)

const secret = "0123456789abcdef0123456789abcdef"

func TestIssuedKeysVerify(t *testing.T) {
	for _, id := range []string{"a", "my.game-2_x", "a.b.c", strings.Repeat("x", 64)} {
		key, err := Issue(secret, id)
		if err != nil {
			t.Fatal(err)
		}
		if app, ok := Verify(secret, key); !ok || app != id {
			t.Errorf("%s: %q %v", key, app, ok)
		}
	}
}

// Released games hold their keys permanently, so the format must never change.
func TestFormatIsStable(t *testing.T) {
	const want = "pk1.demo.ODIUWf1Bdxq0QhfaTmS1xA"
	if key, _ := Issue(secret, "demo"); key != want {
		t.Errorf("%s, want %s", key, want)
	}
}

func TestForgedKeysFail(t *testing.T) {
	key, _ := Issue(secret, "demo")
	sig := key[strings.LastIndexByte(key, '.')+1:]
	for _, bad := range []string{
		"", "pk1.", "pk1.demo", "pk1.demo.", "pk1..", "pk1.." + sig, "demo." + sig,
		"pk1.demo2." + sig, "pk1.Demo." + sig, "pk1.de mo." + sig,
		key + "A", key[:len(key)-1], "pk1.demo.A" + sig, "pk2.demo." + sig,
	} {
		if app, ok := Verify(secret, bad); ok {
			t.Errorf("accepted %q as %q", bad, app)
		}
	}
	for _, s := range []string{"", "short", strings.Repeat("z", 32)} {
		if _, ok := Verify(s, key); ok {
			t.Errorf("accepted with secret %q", s)
		}
	}
	// A short secret must accept nothing, even a key correctly signed with it.
	if _, ok := Verify("", "pk1.demo."+sign("", "demo")); ok {
		t.Error("accepted a key signed with an empty secret")
	}
}

func TestClaimed(t *testing.T) {
	key, _ := Issue(secret, "a.b")
	if app, ok := Claimed(key); !ok || app != "a.b" {
		t.Errorf("%q %v", app, ok)
	}
	for _, bad := range []string{"", "pk_demo", "pk1.a", key + "A", key[:len(key)-1], "pk1.a\n." + key[len(key)-sigLen:]} {
		if app, ok := Claimed(bad); ok {
			t.Errorf("accepted %q as %q", bad, app)
		}
	}
}

func TestIssueRefuses(t *testing.T) {
	for _, c := range [][2]string{{"short", "demo"}, {secret, ""}, {secret, "a b"}, {secret, `a"`}, {secret, strings.Repeat("x", 65)}} {
		if key, err := Issue(c[0], c[1]); err == nil {
			t.Errorf("issued %q for %q", key, c)
		}
	}
}
