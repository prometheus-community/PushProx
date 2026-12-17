// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/promslog"
)

func setRegistrationTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := *registrationTimeout
	*registrationTimeout = d
	t.Cleanup(func() { *registrationTimeout = old })
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startPoll(ctx context.Context, c *Coordinator, fqdn string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := c.WaitForScrapeInstruction(ctx, fqdn)
		done <- err
	}()
	return done
}

func TestKnownClientsKeepsClientWithOpenPoll(t *testing.T) {
	setRegistrationTimeout(t, 50*time.Millisecond)
	c, err := NewCoordinator(promslog.NewNopLogger())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := startPoll(ctx, c, "host-a")
	eventually(t, func() bool { return slices.Contains(c.KnownClients(), "host-a") })

	// Nobody scrapes the client for longer than the registration timeout,
	// but its poll is still open, so it is still connected.
	time.Sleep(3 * *registrationTimeout)
	if got := c.KnownClients(); !slices.Equal(got, []string{"host-a"}) {
		t.Fatalf("KnownClients() = %v, want [host-a] while the poll is open", got)
	}

	cancel()
	if err := <-done; err == nil {
		t.Fatal("expected the cancelled poll to return an error")
	}

	// Once the poll is gone the usual timeout applies.
	time.Sleep(3 * *registrationTimeout)
	if got := c.KnownClients(); len(got) != 0 {
		t.Fatalf("KnownClients() = %v, want none after the poll ended", got)
	}
}

func TestGCKeepsClientWithOpenPoll(t *testing.T) {
	setRegistrationTimeout(t, time.Millisecond)
	c, err := NewCoordinator(promslog.NewNopLogger())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startPoll(ctx, c, "host-a")
	eventually(t, func() bool { return slices.Contains(c.KnownClients(), "host-a") })
	time.Sleep(10 * time.Millisecond)

	c.collect()
	c.mu.Lock()
	_, ok := c.known["host-a"]
	c.mu.Unlock()
	if !ok {
		t.Fatal("client with an open poll was garbage collected")
	}
}

func TestCancelledPollDoesNotTakeScrape(t *testing.T) {
	c, err := NewCoordinator(promslog.NewNopLogger())
	if err != nil {
		t.Fatal(err)
	}

	// The first poll belongs to a connection that has since gone away.
	ctx, cancel := context.WithCancel(context.Background())
	first := startPoll(ctx, c, "host-a")
	eventually(t, func() bool { return slices.Contains(c.KnownClients(), "host-a") })
	cancel()
	<-first

	// A scrape for the client must wait for a live poll rather than be
	// handed to the dead one.
	scrapeCtx, scrapeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scrapeCancel()
	req := httptest.NewRequest(http.MethodGet, "http://host-a:9100/metrics", nil).WithContext(scrapeCtx)
	scrapeErr := make(chan error, 1)
	go func() {
		_, err := c.DoScrape(scrapeCtx, req)
		scrapeErr <- err
	}()

	got := make(chan *http.Request, 1)
	go func() {
		r, err := c.WaitForScrapeInstruction(context.Background(), "host-a")
		if err != nil {
			got <- nil
			return
		}
		got <- r
	}()

	select {
	case r := <-got:
		if r == nil || r.URL.Hostname() != "host-a" {
			t.Fatalf("live poll received %v, want the scrape for host-a", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scrape was not delivered to the live poll")
	}
	scrapeCancel()
	<-scrapeErr
}

func TestHandlePollEndsWhenClientDisconnects(t *testing.T) {
	setRegistrationTimeout(t, 50*time.Millisecond)
	logger := promslog.NewNopLogger()
	c, err := NewCoordinator(logger)
	if err != nil {
		t.Fatal(err)
	}
	h := newHTTPHandler(logger, c, http.NewServeMux())
	srv := httptest.NewServer(h)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/poll", strings.NewReader("host-a"))
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		errc <- err
	}()

	eventually(t, func() bool { return slices.Contains(c.KnownClients(), "host-a") })
	cancel()
	<-errc

	// The server notices the closed connection, drops the poll, and the
	// registration then runs out as usual.
	eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.pollers["host-a"] == 0
	})
	eventually(t, func() bool { return len(c.KnownClients()) == 0 })
}
