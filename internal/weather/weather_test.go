package weather

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/testhttp"
)

const forecast = `{"daily":{"time":["2026-10-27"],"temperature_2m_max":[78],"temperature_2m_min":[61],"weather_code":[0],"wind_speed_10m_max":[9]}}`

func TestForecastCache(t *testing.T) {
	network := testhttp.New()
	var calls atomic.Int32
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		for k, v := range map[string]string{"latitude": "41.8781", "longitude": "-87.6298", "timezone": "America/Chicago", "temperature_unit": "fahrenheit", "wind_speed_unit": "mph", "daily": "temperature_2m_max,temperature_2m_min,weather_code,wind_speed_10m_max"} {
			if q.Get(k) != v {
				t.Errorf("query %s: %q", k, q.Get(k))
			}
		}
		_, _ = w.Write([]byte(forecast))
	}))
	defer srv.Close()
	c := New(srv.URL)
	c.HTTP.Transport = network.Transport()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := c.Forecast(context.Background(), "a", 41.8781, -87.6298, "America/Chicago", "2026-10-27", false)
			if d == nil || d.High != 78 || d.Low != 61 || d.Description() != "Clear" || d.Wind != 9 {
				t.Error("bad forecast")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent cache miss duplicated fetches", calls.Load())
	}
	if d := c.Forecast(context.Background(), "a", 41.8781, -87.6298, "America/Chicago", "2026-10-26", false); d != nil {
		t.Fatal("forecast invented for missing date")
	}
	_ = c.Forecast(context.Background(), "b", 41.8781, -87.6298, "America/Chicago", "2026-10-27", false)
	if calls.Load() != 2 {
		t.Fatal("paper caches not distinct")
	}
	c.mu.Lock()
	for _, e := range c.cache {
		e.until = time.Now().Add(-time.Second)
	}
	c.mu.Unlock()
	if d := c.Forecast(context.Background(), "a", 41.8781, -87.6298, "America/Chicago", "2026-10-27", false); d == nil {
		t.Fatal("stale forecast not served while it refreshes")
	}
	waitIdle(t, c)
	if calls.Load() != 3 {
		t.Fatal("cache did not expire")
	}
}

// waitIdle waits for c's background fetches to finish.
func waitIdle(t *testing.T, c *Client) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		busy := false
		for _, e := range c.cache {
			busy = busy || e.loading != nil
		}
		c.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("background fetch did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestFailureAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       int
	}{{"HTTP failure", forecast, 503}, {"invalid JSON", "oops", 200}, {"missing arrays", `{"daily":{"time":["2026-10-27"]}}`, 200}, {"null temperature", strings.Replace(forecast, "[78]", "[null]", 1), 200}} {
		t.Run(tc.name, func(t *testing.T) {
			network := testhttp.New()
			var calls atomic.Int32
			srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := New(srv.URL)
			c.HTTP.Transport = network.Transport()
			for i := 0; i < 2; i++ {
				if c.Forecast(context.Background(), "a", 0, 0, "UTC", "2026-10-27", false) != nil {
					t.Fatal("failure returned invented weather")
				}
			}
			if calls.Load() != 1 {
				t.Fatal("failures not cached")
			}
			// ...but only briefly, unlike a forecast.
			c.mu.Lock()
			for _, e := range c.cache {
				if until := time.Until(e.until); e.days == nil && (until > failureTTL || until <= 0) {
					t.Error("failure cached for", until)
				}
			}
			c.mu.Unlock()
		})
	}
	network := testhttp.New()
	release := make(chan struct{})
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	c := New(srv.URL)
	c.HTTP.Transport = network.Transport()
	if c.HTTP.Timeout != 5*time.Second {
		t.Fatal("missing 5s timeout")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if c.Forecast(ctx, "a", 0, 0, "UTC", "2026-10-27", false) != nil {
		t.Fatal("timeout returned weather")
	}
	if time.Since(start) > time.Second {
		t.Fatal("did not respect caller deadline")
	}
}

func TestForecastMetric(t *testing.T) {
	network := testhttp.New()
	var units []string
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		units = append(units, r.URL.Query().Get("temperature_unit")+"/"+r.URL.Query().Get("wind_speed_unit"))
		_, _ = w.Write([]byte(forecast))
	}))
	defer srv.Close()
	c := New(srv.URL)
	c.HTTP.Transport = network.Transport()
	c.Forecast(context.Background(), "a", 1, 2, "UTC", "2026-10-27", true)
	c.Forecast(context.Background(), "a", 1, 2, "UTC", "2026-10-27", false)
	// Metric and imperial are cached apart.
	if strings.Join(units, " ") != "celsius/kmh fahrenheit/mph" {
		t.Fatal(units)
	}
}

// A slow or failing refresh never holds up a caller: the last forecast is
// served at once while the refresh runs, and kept when it fails.
func TestSlowRefreshServesLastForecast(t *testing.T) {
	network := testhttp.New()
	var mode atomic.Int32 // 0 serves forecast, 1 is slow then fails, 2 serves an update
	release := make(chan struct{})
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			select {
			case <-release:
			case <-r.Context().Done():
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case 2:
			_, _ = w.Write([]byte(strings.Replace(forecast, "[78]", "[80]", 1)))
		default:
			_, _ = w.Write([]byte(forecast))
		}
	}))
	defer srv.Close()
	c := New(srv.URL)
	c.HTTP.Transport = network.Transport()
	get := func() (*Day, time.Duration) {
		start := time.Now()
		d := c.Forecast(context.Background(), "a", 0, 0, "UTC", "2026-10-27", false)
		return d, time.Since(start)
	}
	expire := func() {
		c.mu.Lock()
		for _, e := range c.cache {
			e.until = time.Now().Add(-time.Second)
		}
		c.mu.Unlock()
	}
	if d, _ := get(); d == nil || d.High != 78 {
		t.Fatal("first forecast", d)
	}

	mode.Store(1)
	expire()
	for range 3 {
		// The refresh is still waiting on the server.
		if d, took := get(); d == nil || d.High != 78 || took > 100*time.Millisecond {
			t.Fatalf("stale forecast %v after %v while a refresh hangs", d, took)
		}
	}
	close(release)
	waitIdle(t, c)
	if d, took := get(); d == nil || d.High != 78 || took > 100*time.Millisecond {
		t.Fatalf("last forecast %v after %v once a refresh failed", d, took)
	}

	mode.Store(2)
	expire()
	get()
	waitIdle(t, c)
	if d, _ := get(); d == nil || d.High != 80 {
		t.Fatal("refreshed forecast not served", d)
	}
}

// With nothing cached yet, a caller waits at most FirstWait; the forecast
// lands in the cache for the next one.
func TestSlowFirstFetchWaitsOnlyBriefly(t *testing.T) {
	network := testhttp.New()
	release := make(chan struct{})
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(forecast))
	}))
	defer srv.Close()
	c := New(srv.URL)
	c.HTTP.Transport = network.Transport()
	c.FirstWait = 20 * time.Millisecond
	start := time.Now()
	if d := c.Forecast(context.Background(), "a", 0, 0, "UTC", "2026-10-27", false); d != nil {
		t.Fatal("forecast before the service answered", d)
	}
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Fatal("first request held for", took)
	}
	close(release)
	waitIdle(t, c)
	if d := c.Forecast(context.Background(), "a", 0, 0, "UTC", "2026-10-27", false); d == nil || d.High != 78 {
		t.Fatal("background fetch not cached", d)
	}
}
