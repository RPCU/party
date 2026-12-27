// Package config reads the settings.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Config is what the PARTY_* environment variables say.
type Config struct {
	Demo         bool
	Port         string
	DataFile     string
	PublicURL    string
	Issuer       string
	ClientID     string
	ClientSecret string
	// Jellyfin is off without an address and a key.
	JellyfinURL    string
	JellyfinPublic string
	JellyfinKey    string
	// Discord is the webhook that hears about new parties. Empty: off.
	Discord string
}

// Load reads the settings through getenv.
func Load(getenv func(string) string) (Config, error) {
	get := func(name, fallback string) string {
		if v := strings.TrimSpace(getenv("PARTY_" + name)); v != "" {
			return v
		}
		return fallback
	}
	address := func(name string) string { return strings.TrimRight(get(name, ""), "/") }
	c := Config{
		Demo: get("DEMO", "") == "true", Port: get("LISTEN_PORT", "8080"), DataFile: get("DATA_FILE", "/data/party.json"),
		PublicURL: address("PUBLIC_URL"), Issuer: address("OIDC_ISSUER"), ClientID: get("OIDC_CLIENT_ID", ""), ClientSecret: get("OIDC_CLIENT_SECRET", ""),
		JellyfinURL: address("JELLYFIN_URL"), JellyfinPublic: address("JELLYFIN_PUBLIC_URL"), JellyfinKey: get("JELLYFIN_API_KEY", ""),
		Discord: get("DISCORD_WEBHOOK", ""),
	}
	if c.JellyfinPublic == "" {
		c.JellyfinPublic = c.JellyfinURL
	}
	if c.Demo {
		return c, nil
	}
	var errs []error
	for _, r := range [][2]string{{"PUBLIC_URL", c.PublicURL}, {"OIDC_ISSUER", c.Issuer}, {"OIDC_CLIENT_ID", c.ClientID}, {"OIDC_CLIENT_SECRET", c.ClientSecret}} {
		if r[1] == "" {
			errs = append(errs, fmt.Errorf("PARTY_%s is required", r[0]))
		}
	}
	for _, r := range [][2]string{{"PUBLIC_URL", c.PublicURL}, {"OIDC_ISSUER", c.Issuer}} {
		if u, err := url.Parse(r[1]); r[1] != "" && (err != nil || u.Scheme != "https" || u.Host == "") {
			errs = append(errs, fmt.Errorf("PARTY_%s must be an https:// address", r[0]))
		}
	}
	return c, errors.Join(errs...)
}
