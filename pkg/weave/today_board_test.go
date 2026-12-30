package weave

import "testing"

func TestTodayBoardTitlePrivacy(t *testing.T) {
	filter := titleFilter("ann", "Ann Grove")
	for _, title := range []string{"chat/mail", "--flag=value", `escape \-`, "showcase-video-four-assistants", "token budget", "dhnt.io/x", "Planning a release", "password prompt", "secret key", "key rotation", "one / two", "abcdefghijklmnopqrstuvwxyzabcdefghij", "1234567890123456789012345678901234"} {
		if got := filter(title); got != title {
			t.Errorf("%q became %q", title, got)
		}
	}
	for title, want := range map[string]string{
		"Open /home/ann/file now":                "Open [path] now",
		"See ~/docs/notes":                       "See [path]",
		`Check C:\work\notes.txt`:                "Check [path]",
		"Email a.b+notes@example.test today":     "Email [private] today",
		"Visit 10.1.2.3 now":                     "Visit [private] now",
		"IP:10.2.3.4:443":                        "IP:[private]:443",
		"Loopback ::1":                           "Loopback [private]",
		"Host 10.2.3.4:443":                      "Host [private]:443",
		"api_key=small":                          "api_key=[key]",
		"Host 2001:db8::1":                       "Host [private]",
		"With Ann Grove today":                   "With [private] today",
		"Ask ann for help":                       "Ask [private] for help",
		"Rotate sk-12345678 now":                 "Rotate [key] now",
		"Rotate ghp_abcdefgh now":                "Rotate [key] now",
		"token=short now":                        "token=[key] now",
		"password: abc def":                      "password: [key] def",
		"secret=s3cr3t":                          "secret=[key]",
		"key: 123":                               "key: [key]",
		"id abcdefghijklmnopqrstuvwxyz123456 ok": "id [key] ok",
	} {
		if got := filter(title); got != want {
			t.Errorf("%q became %q, want %q", title, got, want)
		}
	}
}
