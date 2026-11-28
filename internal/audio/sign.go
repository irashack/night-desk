package audio

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// URLLifetime is how long a signed audio URL plays. iOS hands media to its
// own loader, which does not send the reader's HttpOnly session cookie, so
// the audio file is authorised by its URL instead: a signature over the
// paper, date, file and expiry.
const URLLifetime = 12 * time.Hour

// Expiry is when a URL handed out at now expires: URLLifetime later,
// rounded up to the hour so the URL (and the reader API's ETag over an
// edition carrying it) stays the same within the hour.
func Expiry(now time.Time) time.Time {
	return now.Add(URLLifetime + time.Hour).Truncate(time.Hour)
}

// Signer signs and checks audio URLs with a key kept in the data directory.
type Signer struct{ key []byte }

// LoadSigner reads dir/audio-url.key, creating it on first use. Deleting the
// file invalidates every audio URL handed out.
func LoadSigner(dir string) (*Signer, error) {
	path := filepath.Join(dir, "audio-url.key")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		b = make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			return LoadSigner(dir)
		}
		if err != nil {
			return nil, err
		}
		if _, err = f.Write(b); err != nil {
			f.Close()
			return nil, err
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, errors.New("audio-url.key: must hold 32 bytes")
	}
	return &Signer{key: b}, nil
}

// NewSigner returns a signer with a given key (tests).
func NewSigner(key []byte) *Signer { return &Signer{key: key} }

func (s *Signer) mac(paper, date, file string, exp int64) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(paper + "\x00" + date + "\x00" + file + "\x00" + strconv.FormatInt(exp, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

// URL is the path that plays file until exp.
func (s *Signer) URL(paper, date, file string, exp time.Time) string {
	e := exp.Unix()
	q := url.Values{"exp": {strconv.FormatInt(e, 10)}, "sig": {s.mac(paper, date, file, e)}}
	return "/audio/" + paper + "/" + date + "/" + file + ".flac?" + q.Encode()
}

// Check reports whether exp and sig authorise file at now.
func (s *Signer) Check(paper, date, file, exp, sig string, now time.Time) bool {
	e, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || now.Unix() > e || e > now.Add(URLLifetime+time.Hour+time.Minute).Unix() {
		return false
	}
	return hmac.Equal([]byte(sig), []byte(s.mac(paper, date, file, e)))
}
