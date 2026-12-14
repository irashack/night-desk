package gather

import (
	"context"
	"errors"
	"net/http"

	"github.com/irashack/night-desk/internal/fetch"
)

// MaxPageText bounds stored article text, as the worker's snapshots do.
const MaxPageText = 200 * 1024

// ErrNoText is a page that was fetched but held no text to read.
var ErrNoText = errors.New("page has no readable text")

// PageText fetches one article through client, a guarded client from
// fetch.New, and extracts its text the way the worker does (Readability,
// JSON-LD, then AMP), as plain paragraphs within MaxPageText. It is the
// reader's fetch on first open: one try, no retries, no host cool-off. Errors
// are fetch's (ErrRefused, ErrRequest, ErrTooLarge, *StatusError) or ErrNoText.
func PageText(ctx context.Context, client *http.Client, link string) (string, error) {
	if !validURL(link) {
		return "", fetch.ErrRefused
	}
	page, final, err := fetch.Read(ctx, client, link, MaxArticleBytes)
	if err != nil {
		return "", err
	}
	_, text, _ := extractText(Readability{}, nil, final, page, func(amp string) ([]byte, string, error) {
		return fetch.Read(ctx, client, amp, MaxArticleBytes)
	})
	text = capText(plainText(text), MaxPageText)
	if text == "" {
		return "", ErrNoText
	}
	return text, nil
}
