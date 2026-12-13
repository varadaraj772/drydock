package state

import (
	"net/url"
	"strings"
)

// sanitizeRepoURL removes credentials embedded in HTTP(S) repository URLs.
// SSH usernames such as git@ are kept because they are not secrets.
func sanitizeRepoURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		u.User = nil
	default:
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.User(u.User.Username())
		}
	}
	return u.String()
}
