package notify

import (
	"net/url"
	"slices"
	"strings"
)

const redactedMark = "[redacted]"

// Redact replaces every secret, and its URL-escaped forms, in msg.
func Redact(msg string, secrets ...string) string {
	var all []string
	for _, s := range secrets {
		if len(s) < 4 { // too short to be a credential; would mangle the text
			continue
		}
		all = append(all, s, url.QueryEscape(s), url.PathEscape(s))
	}
	// Longest first, so a secret holding another is removed whole.
	slices.SortFunc(all, func(a, b string) int { return len(b) - len(a) })
	for _, s := range all {
		msg = strings.ReplaceAll(msg, s, redactedMark)
	}
	return msg
}

// secretsOf lists everything of a channel that must not appear in a message,
// including the parts of a webhook URL that can carry a token.
func secretsOf(c Channel) []string {
	out := []string{c.Secrets.BotToken.Reveal(), c.Secrets.URL.Reveal(), c.Secrets.SigningSecret.Reveal()}
	for _, v := range c.Secrets.Headers {
		out = append(out, v.Reveal())
	}
	if u, err := url.Parse(c.Secrets.URL.Reveal()); err == nil {
		if u.Path != "/" {
			out = append(out, u.Path, u.EscapedPath())
		}
		out = append(out, u.RawQuery)
		for _, vs := range u.Query() {
			out = append(out, vs...)
		}
		for _, part := range strings.Split(u.Path, "/") {
			if len(part) >= 8 {
				out = append(out, part)
			}
		}
		if u.User != nil {
			pw, _ := u.User.Password()
			out = append(out, u.User.String(), pw)
		}
	}
	return out
}
