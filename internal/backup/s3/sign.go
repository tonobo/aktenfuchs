package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	algorithm  = "AWS4-HMAC-SHA256"
	amzTime    = "20060102T150405Z"
	emptyHash  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	hashHeader = "X-Amz-Content-Sha256"
	dateHeader = "X-Amz-Date"
)

// Sign adds the headers of Signature Version 4. The path of the URL must be
// encoded by Escape already, and hash is that of the body.
func Sign(r *http.Request, accessKeyID, secret, region, hash string, now time.Time) {
	at := now.UTC().Format(amzTime)
	r.Header.Set(dateHeader, at)
	r.Header.Set(hashHeader, hash)

	names := []string{"host"}
	values := map[string]string{"host": r.Host}
	if r.Host == "" {
		values["host"] = r.URL.Host
	}
	for k, v := range r.Header {
		k = strings.ToLower(k)
		if strings.HasPrefix(k, "x-amz-") || k == "content-md5" || k == "content-type" || k == "range" {
			names = append(names, k)
			values[k] = strings.Join(strings.Fields(strings.Join(v, ",")), " ")
		}
	}
	slices.Sort(names)
	var headers strings.Builder
	for _, n := range names {
		headers.WriteString(n + ":" + values[n] + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), canonicalQuery(r), headers.String(), signed, hash}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	scope := at[:8] + "/" + region + "/s3/aws4_request"
	toSign := strings.Join([]string{algorithm, at, scope, hex.EncodeToString(sum[:])}, "\n")

	key := []byte("AWS4" + secret)
	for _, part := range []string{at[:8], region, "s3", "aws4_request"} {
		key = mac(key, part)
	}
	r.Header.Set("Authorization", algorithm+" Credential="+accessKeyID+"/"+scope+",SignedHeaders="+signed+",Signature="+hex.EncodeToString(mac(key, toSign)))
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

func canonicalQuery(r *http.Request) string {
	var parts []string
	for k, values := range r.URL.Query() {
		for _, v := range values {
			parts = append(parts, Escape(k, false)+"="+Escape(v, false))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}

// Escape encodes everything but letters, digits and "-._~", and slashes unless
// path is set.
func Escape(s string, path bool) string {
	const upper = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 || path && c == '/' {
			b.WriteByte(c)
			continue
		}
		b.WriteString(string([]byte{'%', upper[c>>4], upper[c&15]}))
	}
	return b.String()
}
