package logging

import (
	"regexp"
	"strings"
)

var (
	ageSecretRe  = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Za-z]+`)
	bearerRe     = regexp.MustCompile(`(?i)Bearer\s+[^\s"']+`)
	urlCredsRe   = regexp.MustCompile(`(https?://)([^/\s@]+)@`)
	queryParamRe = regexp.MustCompile(`(?i)\b(password|passwd|token|secret|https_pat|api_key|private_key)=([^\s&"']+)`)
)

// RedactString masks known secret patterns (age private keys, Bearer tokens, URL credentials, query secrets).
func RedactString(s string) string {
	if s == "" {
		return s
	}
	out := ageSecretRe.ReplaceAllString(s, "[REDACTED_AGE_KEY]")
	out = bearerRe.ReplaceAllString(out, "Bearer [REDACTED]")
	out = urlCredsRe.ReplaceAllString(out, "${1}[REDACTED]@")
	out = queryParamRe.ReplaceAllString(out, "${1}=[REDACTED]")
	return out
}

// IsSecretKey reports whether a structured log attribute key holds sensitive credential data.
func IsSecretKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	if k == "pat" || strings.HasSuffix(k, "_pat") || strings.HasPrefix(k, "pat_") {
		return true
	}
	for _, needle := range []string{
		"token",
		"password",
		"passwd",
		"secret",
		"private_key",
		"age_private_key",
		"env_plaintext",
		"authorization",
		"ssh_key",
		"passphrase",
		"credentials",
	} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	return false
}
