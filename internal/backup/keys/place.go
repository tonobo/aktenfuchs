package keys

import (
	"errors"
	"net/url"
	"strings"
)

const placeScheme = "aktenfuchs-backup"

// Place says where a backup is and how to read it: the second code of a recovery
// sheet. Alone it gives away only the number, the sizes and the times of
// encrypted objects. Together with a recovery key it is all somebody needs to
// read every document, from anywhere.
type Place struct {
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region"`
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix"`
	VirtualHost     bool   `json:"virtualHost,omitempty"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

// String hides the access key from logs. Text returns it.
func (p Place) String() string { return p.Endpoint + "/" + p.Bucket + "/" + p.Prefix }

// GoString hides the access key from logs, too.
func (p Place) GoString() string { return p.String() }

// Text is the place as an address for a QR code.
func (p Place) Text() string {
	q := url.Values{"e": {p.Endpoint}, "r": {p.Region}, "b": {p.Bucket}, "p": {p.Prefix}, "k": {p.AccessKeyID}, "s": {p.SecretAccessKey}}
	if p.VirtualHost {
		q.Set("v", "1")
	}
	return placeScheme + ":?" + q.Encode()
}

// ParsePlace reads what Text wrote.
func ParsePlace(s string) (Place, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != placeScheme {
		return Place{}, errors.New("this is not the address of a backup") // err may quote the secret
	}
	q := u.Query()
	p := Place{Endpoint: q.Get("e"), Region: q.Get("r"), Bucket: q.Get("b"), Prefix: q.Get("p"), VirtualHost: q.Get("v") == "1",
		AccessKeyID: q.Get("k"), SecretAccessKey: q.Get("s")}
	if p.Endpoint == "" || p.Bucket == "" {
		return Place{}, errors.New("the address of the backup is incomplete")
	}
	return p, nil
}
