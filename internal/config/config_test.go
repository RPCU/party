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
