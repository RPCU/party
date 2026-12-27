package config

import (
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	if _, err := Load(func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "PARTY_OIDC_CLIENT_SECRET") {
		t.Errorf("missing settings: %v", err)
	}
	env := map[string]string{"PARTY_PUBLIC_URL": "http://x", "PARTY_OIDC_ISSUER": "https://id/", "PARTY_OIDC_CLIENT_ID": "a", "PARTY_OIDC_CLIENT_SECRET": "b"}
	if _, err := Load(func(k string) string { return env[k] }); err == nil {
		t.Error("a plain http address is accepted")
	}
	env["PARTY_PUBLIC_URL"] = "https://x/"
	c, err := Load(func(k string) string { return env[k] })
	if err != nil || c.PublicURL != "https://x" || c.Issuer != "https://id" || c.Port != "8080" {
		t.Errorf("%+v, %v", c, err)
	}
}

func TestSignIn(t *testing.T) {
	load := func(more map[string]string) (Config, error) {
		env := map[string]string{"PARTY_PUBLIC_URL": "https://x", "PARTY_JELLYFIN_URL": "http://jf", "PARTY_JELLYFIN_API_KEY": strings.Repeat("k", MinKey)}
		for k, v := range more {
			env[k] = v
		}
		return Load(func(k string) string { return env[k] })
	}
	if _, err := load(nil); err == nil || !strings.Contains(err.Error(), "PARTY_OIDC_ISSUER") {
		t.Errorf("OpenID is the default: %v", err)
	}
	if c, err := load(map[string]string{"PARTY_SIGN_IN": "Jellyfin"}); err != nil || c.HasOpenID() || !c.HasJellyfin() {
		t.Errorf("Jellyfin alone needs no provider: %v", err)
	}
	if _, err := load(map[string]string{"PARTY_SIGN_IN": "both"}); err == nil {
		t.Error("both needs a provider")
	}
	for _, bad := range []map[string]string{{"PARTY_SIGN_IN": "none"}, {"PARTY_SIGN_IN": "jellyfin", "PARTY_JELLYFIN_API_KEY": "short"}, {"PARTY_SIGN_IN": "jellyfin", "PARTY_JELLYFIN_URL": ""}} {
		if _, err := load(bad); err == nil {
			t.Errorf("%v is accepted", bad)
		}
	}
}
