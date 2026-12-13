package state

import "testing"

func TestSanitizeRepoURL(t *testing.T) {
	cases := map[string]string{
		"https://user:token@example.com/repo.git": "https://example.com/repo.git",
		"https://ghp_token@example.com/repo.git":  "https://example.com/repo.git",
		"ssh://git@example.com/repo.git":          "ssh://git@example.com/repo.git",
		"ssh://git:secret@example.com/repo.git":   "ssh://git@example.com/repo.git",
		"git@example.com:org/repo.git":            "git@example.com:org/repo.git",
		"https://example.com/repo.git":            "https://example.com/repo.git",
	}
	for in, want := range cases {
		if got := sanitizeRepoURL(in); got != want {
			t.Errorf("sanitizeRepoURL(%q) = %q, want %q", in, got, want)
		}
	}
}
