// Package weather supplies optional Open-Meteo daily forecasts, cached for an
// hour and refreshed in the background.
package weather

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

type Day struct {
	Date            string
	High, Low, Wind float64
	Code            int
}
type entry struct {
	// days is the last forecast that arrived; a failed refresh keeps it.
	days []Day
	// until is when days go stale and the next request starts a refresh.
	until time.Time
	// fetched is set once the first fetch for this key has finished.
	fetched bool
	// loading is non-nil while a fetch runs and closes when it ends.
	loading chan struct{}
}
type Client struct {
	BaseURL string
	HTTP    *http.Client
	// FirstWait is how long a request waits for a key's first forecast. Every
	// later request is served from the cache at once while it refreshes.
	FirstWait time.Duration
	mu        sync.Mutex
	cache     map[string]*entry
}

// failureTTL is how long a failed fetch is remembered before the next
// reader's page asks again.
const failureTTL = 2 * time.Minute

// fetchTimeout bounds one background fetch.
const fetchTimeout = 5 * time.Second

func New(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "https://api.open-meteo.com/v1/forecast"
	}
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Timeout: fetchTimeout}, FirstWait: 200 * time.Millisecond, cache: map[string]*entry{}}
}

// Forecast returns date's forecast, in metric units (°C, km/h) when metric
// is set and imperial (°F, mph) otherwise. It never waits on Open-Meteo for
// longer than FirstWait, and only for a key's first forecast: a stale or
// failed forecast is refreshed in the background while the last one that
// arrived is served, so a slow or failing service does not hold up a page.
func (c *Client) Forecast(ctx context.Context, paper string, lat, lon float64, zone, date string, metric bool) *Day {
	key := fmt.Sprintf("%s/%g/%g/%s/%v", paper, lat, lon, zone, metric)
	c.mu.Lock()
	e := c.cache[key]
	if e == nil {
		e = &entry{}
		c.cache[key] = e
	}
	if e.loading == nil && !time.Now().Before(e.until) {
		e.loading = make(chan struct{})
		go c.refresh(e, lat, lon, zone, metric)
	}
	days, loading, first := e.days, e.loading, !e.fetched
	c.mu.Unlock()
	if first && loading != nil {
		timer := time.NewTimer(c.FirstWait)
		defer timer.Stop()
		select {
		case <-loading:
		case <-timer.C:
		case <-ctx.Done():
		}
		c.mu.Lock()
		days = e.days
		c.mu.Unlock()
	}
	return find(days, date)
}

// refresh fetches e's forecast apart from any reader's request, so a reader
// leaving the page does not cancel it. A failure keeps the last forecast and
// is retried after failureTTL, so one blip does not hide the box for an hour.
func (c *Client) refresh(e *entry, lat, lon float64, zone string, metric bool) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	days := c.fetch(ctx, lat, lon, zone, metric)
	c.mu.Lock()
	defer c.mu.Unlock()
	if days != nil {
		e.days = days
		e.until = time.Now().Add(time.Hour)
	} else {
		e.until = time.Now().Add(failureTTL)
	}
	e.fetched = true
	close(e.loading)
	e.loading = nil
}
func find(days []Day, date string) *Day {
	for _, d := range days {
		if d.Date == date {
			return &d
		}
	}
	return nil
}
func (c *Client) fetch(ctx context.Context, lat, lon float64, zone string, metric bool) []Day {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return nil
	}
	q := u.Query()
	q.Set("latitude", strconv.FormatFloat(lat, 'f', -1, 64))
	q.Set("longitude", strconv.FormatFloat(lon, 'f', -1, 64))
	q.Set("timezone", zone)
	q.Set("daily", "temperature_2m_max,temperature_2m_min,weather_code,wind_speed_10m_max")
	if metric {
		q.Set("temperature_unit", "celsius")
		q.Set("wind_speed_unit", "kmh")
	} else {
		q.Set("temperature_unit", "fahrenheit")
		q.Set("wind_speed_unit", "mph")
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil
	}
	var v struct {
		Daily struct {
			Time []string   `json:"time"`
			High []*float64 `json:"temperature_2m_max"`
			Low  []*float64 `json:"temperature_2m_min"`
			Code []*int     `json:"weather_code"`
			Wind []*float64 `json:"wind_speed_10m_max"`
		} `json:"daily"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v) != nil {
		return nil
	}
	d := v.Daily
	if len(d.Time) != len(d.High) || len(d.Time) != len(d.Low) || len(d.Time) != len(d.Code) || len(d.Time) != len(d.Wind) {
		return nil
	}
	days := make([]Day, 0, len(d.Time))
	for i := range d.Time {
		if d.High[i] == nil || d.Low[i] == nil || d.Wind[i] == nil || d.Code[i] == nil {
			continue
		}
		days = append(days, Day{d.Time[i], *d.High[i], *d.Low[i], *d.Wind[i], *d.Code[i]})
	}
	return days
}
func (d Day) Description() string {
	switch d.Code {
	case 0:
		return "Clear"
	case 1, 2:
		return "Partly cloudy"
	case 3:
		return "Overcast"
	case 45, 48:
		return "Fog"
	case 51, 53, 55, 56, 57:
		return "Drizzle"
	case 61, 63, 65, 66, 67, 80, 81, 82:
		return "Rain"
	case 71, 73, 75, 77, 85, 86:
		return "Snow"
	case 95, 96, 99:
		return "Thunderstorms"
	}
	return "Forecast"
}
