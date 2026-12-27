package signin

import "testing"

func TestOrigin(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{"Mail.Example.org": "https://mail.example.org", " mail.example.org:443 ": "https://mail.example.org", "mail.example.org.": "https://mail.example.org",
		"mail.example.org:8443": "https://mail.example.org:8443", "müller.example": "https://xn--mller-kva.example",
		"": "", "a/b": "", "a?b": "", "a#b": "", "u@a": "", "https://a": "", "[::1]": "", "a b": "", ":443": ""} {
		if got, ok := Origin(host); got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", host, got, ok, want)
		}
	}
	const at = "https://mail.example.org"
	for address, want := range map[string]bool{at: true, at + "/token": true, "https://MAIL.example.org:443/token?x=y": true,
		"http://mail.example.org/token": false, at + ":8443/token": false, "https://example.org/token": false, "https://mail.example.org.evil.example/": false,
		"https://u@mail.example.org/": false, at + "/#x": false, "javascript:alert(1)": false, "/token": false, "": false} {
		if got := SameOrigin(at, address); got != want {
			t.Errorf("%q: %v", address, got)
		}
	}
}
