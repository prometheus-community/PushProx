// Copyright 2020 The Prometheus Authors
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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/common/promslog"
)

func prepareTest() (*httptest.Server, Coordinator) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "GET /index.html HTTP/1.0\n\nOK")
	}))
	c := Coordinator{logger: promslog.NewNopLogger()}
	*proxyURL = ts.URL
	return ts, c
}

func TestDoScrape(t *testing.T) {
	ts, c := prepareTest()
	defer ts.Close()

	req, err := http.NewRequest("GET", ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Add("X-Prometheus-Scrape-Timeout-Seconds", "10.0")
	*myFqdn = ts.URL
	c.doScrape(req, ts.Client())
}

func TestHandleErr(t *testing.T) {
	ts, c := prepareTest()
	defer ts.Close()

	req, err := http.NewRequest("GET", ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.handleErr(req, ts.Client(), errors.New("test error"))
}

func TestLoop(t *testing.T) {
	ts, c := prepareTest()
	defer ts.Close()
	if err := c.doPoll(ts.Client()); err != nil {
		t.Fatal(err)
	}
}

func TestDoPushProxyError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Error pushing: context deadline exceeded", http.StatusInternalServerError)
	}))
	defer ts.Close()
	c := Coordinator{logger: promslog.NewNopLogger()}
	*proxyURL = ts.URL

	req, err := http.NewRequest("GET", ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	scrapeResp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       http.NoBody,
		Header:     http.Header{},
	}
	err = c.doPush(scrapeResp, req, ts.Client())
	if err == nil {
		t.Fatal("expected an error when the proxy rejects the push")
	}
	if !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("unexpected error: %v", err)
	}
}
