package runner

import (
	"regexp"
	"strings"
)

var (
	userinfoRe  = regexp.MustCompile(`://[^/\s"'@]+(?:/[^/\s"'@]+)?@`)
	secretKeyRe = regexp.MustCompile(`(?i)(secret|token|passw|pwd|_pw$|_pass$|credential|private|api_?key|access_?key|webhook)`)
)

const minSecretLen = 6

func redact(msg string, env []string) string {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if len(v) >= minSecretLen && secretKeyRe.MatchString(k) {
			msg = strings.ReplaceAll(msg, v, "***")
		}
	}
	return userinfoRe.ReplaceAllString(msg, "://***@")
}
