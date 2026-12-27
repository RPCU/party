package jellyfin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Why there is no account yet.
var (
	// ErrWaiting means that nobody accepted the code yet.
	ErrWaiting = errors.New("the code waits to be accepted")
	// ErrQuickOff means that Quick Connect is switched off in Jellyfin.
	ErrQuickOff = errors.New("Quick Connect is off in Jellyfin") //nolint:staticcheck // a name
	// ErrNoAccount means that nothing tells which Jellyfin account someone has.
	ErrNoAccount = fmt.Errorf("no known account: %w", ErrNone)
)

// prefix marks people who sign in to RPCU Party with Jellyfin itself.
const prefix = "jellyfin:"

// Subject names someone who signs in with a Jellyfin account.
func Subject(account string) string {
	return prefix + strings.ToLower(strings.ReplaceAll(account, "-", ""))
}

// IsSubject tells whether someone signs in with a Jellyfin account.
func IsSubject(subject string) bool { return strings.HasPrefix(subject, prefix) }

// quick calls Jellyfin's own API, as any app does before a sign-in.
func (c *Client) quick(ctx context.Context, method, path, token string, in, out any) (int, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.root+path, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	auth := fmt.Sprintf(`MediaBrowser Client="RPCU Party", Device="RPCU Party", DeviceId="party-%s", Version="1"`, rand.Text())
	if token != "" {
		auth += fmt.Sprintf(`, Token="%s"`, token)
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 || out == nil {
		return res.StatusCode, nil
	}
	return res.StatusCode, json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

// Ask starts a Quick Connect: someone types the code in a Jellyfin app they are
// signed in to, however they did it. The secret is for Accepted.
func (c *Client) Ask(ctx context.Context) (code, secret string, err error) {
	var a struct{ Code, Secret string }
	status, err := c.quick(ctx, http.MethodPost, "/QuickConnect/Initiate", "", nil, &a)
	switch {
	case err != nil:
		return "", "", err
	case status == http.StatusUnauthorized:
		return "", "", ErrQuickOff
	case status != http.StatusOK || a.Code == "" || a.Secret == "":
		return "", "", fmt.Errorf("Quick Connect answered %d", status) //nolint:staticcheck // a name
	}
	return a.Code, a.Secret, nil
}

// Accepted tells who accepted the code: ErrWaiting if nobody did yet, ErrNone if
// it is too old. The sign-in that Jellyfin makes for it is ended at once: only
// the account's id and name are of use.
func (c *Client) Accepted(ctx context.Context, secret string) (Account, error) {
	var state struct{ Authenticated bool }
	status, err := c.quick(ctx, http.MethodGet, "/QuickConnect/Connect?"+url.Values{"secret": {secret}}.Encode(), "", nil, &state)
	switch {
	case err != nil:
		return Account{}, err
	case status == http.StatusNotFound:
		return Account{}, ErrNone
	case status == http.StatusUnauthorized:
		return Account{}, ErrQuickOff
	case status != http.StatusOK:
		return Account{}, fmt.Errorf("Quick Connect answered %d", status) //nolint:staticcheck // a name
	case !state.Authenticated:
		return Account{}, ErrWaiting
	}
	var in struct {
		AccessToken string
		User        Account
	}
	status, err = c.quick(ctx, http.MethodPost, "/Users/AuthenticateWithQuickConnect", "", map[string]string{"Secret": secret}, &in)
	if err != nil {
		return Account{}, err
	}
	if status != http.StatusOK || in.User.ID == "" {
		return Account{}, fmt.Errorf("Jellyfin refused the sign-in: %d", status) //nolint:staticcheck // a name
	}
	// Without an answer it stays in the person's list of devices, unused: nobody has its token.
	_, _ = c.quick(ctx, http.MethodPost, "/Sessions/Logout", in.AccessToken, nil, nil)
	return in.User, nil
}
