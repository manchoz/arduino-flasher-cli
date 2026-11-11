// This file is part of arduino-flasher-cli.
//
// SPDX-FileCopyrightText: Arduino s.r.l. and/or its affiliated companies
// SPDX-License-Identifier: GPL-3.0-or-later

package list

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/arduino/arduino-flasher-cli/cmd/feedback"
	"github.com/arduino/arduino-flasher-cli/internal/registry"
)

type manifestTransport struct {
	releases   registry.Releases
	additional map[string]registry.Releases
	requests   []string
}

func (s *manifestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.requests = append(s.requests, req.URL.String())
	status := http.StatusOK
	var body []byte
	images, added := s.additional[req.URL.String()]
	if !added {
		images = s.releases
	}
	switch {
	case added || req.URL.String() == "https://downloads.arduino.cc/debian-im/Stable/info.json":
		var releases []map[string]string
		for _, rel := range images {
			board, ok := registry.BoardByID(rel.Board)
			if !ok {
				return nil, fmt.Errorf("unknown fixture board %s", rel.Board)
			}
			releases = append(releases, map[string]string{
				"board": board.Label, "os": rel.OS, "version": rel.Version,
				"url": rel.Url, "sha256": rel.Sha256,
			})
		}
		var err error
		body, err = json.Marshal(map[string]any{"releases": releases})
		if err != nil {
			return nil, err
		}
	case req.URL.String() == "https://downloads.arduino.cc/ubuntu-im/Stable/info.json":
		status = http.StatusNotFound
	default:
		return nil, fmt.Errorf("list must not download images: %s", req.URL)
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

func setupList(t *testing.T) (*manifestTransport, registry.Release) {
	t.Helper()
	t.Setenv("ARDUINO_FLASHER_ADDITIONAL_URLS", "")
	t.Setenv("ARDUINO_FLASHER_ADDITIONAL_HEADERS", "")
	rel := registry.Release{
		Board: registry.UnoQ.ID, OS: "debian", Version: "20250915-173",
		Url: "https://images.example/image.tar.zst", FileName: "image.tar.zst",
		Sha256: strings.Repeat("a", 64),
	}
	transport := &manifestTransport{releases: registry.Releases{rel}}
	original := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: transport}
	t.Cleanup(func() { http.DefaultClient = original })
	return transport, rel
}

func executeList(t *testing.T, args ...string) string {
	t.Helper()
	var output bytes.Buffer
	feedback.SetOut(&output)
	t.Cleanup(func() { feedback.SetOut(os.Stdout) })
	cmd := NewListCmd()
	cmd.SetArgs(args)
	require.NoError(t, cmd.ExecuteContext(context.Background()))
	return output.String()
}

func TestListCombinesBoardsAndOnlyShowsSourcesWithFlag(t *testing.T) {
	for _, withSources := range []bool{false, true} {
		t.Run(fmt.Sprintf("sources=%t", withSources), func(t *testing.T) {
			transport, uno := setupList(t)
			ventuno := uno
			ventuno.Board, ventuno.OS, ventuno.Version = "ventunoq", "ubuntu", "20250917-175"
			additionalURL := "http://lan-host.local:8080/info.json"
			custom := uno
			custom.Version = "20250916-174"
			transport.additional = map[string]registry.Releases{
				"https://downloads.arduino.cc/ubuntu-im/Stable/info.json": {ventuno},
				additionalURL: {custom},
			}
			var args []string
			if withSources {
				args = []string{"--additional-url", additionalURL}
			} else {
				t.Setenv("ARDUINO_FLASHER_ADDITIONAL_URLS", additionalURL)
			}
			output := executeList(t, args...)
			if withSources {
				sections := strings.Split(output, "\n\n")
				require.Contains(t, sections[0], "unoq")
				require.Contains(t, sections[0], "ventunoq")
				require.Contains(t, sections[0], "debian-im/Stable/info.json")
				require.Contains(t, sections[0], "ubuntu-im/Stable/info.json")
				require.NotContains(t, sections[0], custom.Version)
				require.Equal(t, 1, strings.Count(output, "ARDUINO OFFICIAL"))
				require.Contains(t, sections[1], custom.Version)
			} else {
				require.Contains(t, output, "unoq")
				require.Contains(t, output, "ventunoq")
				require.Contains(t, output, custom.Version, "environment indexes still participate without enabling source headings")
				require.Equal(t, 1, strings.Count(output, "BOARD"), "both boards belong to the same table")
				require.NotContains(t, output, "SOURCE")
				require.NotContains(t, output, "Index:")
				require.NotContains(t, output, "https://")
				require.NotContains(t, output, "across all sources")
			}
		})
	}
}

func TestListGroupsBySourceAndHighlightsTrust(t *testing.T) {
	transport, rel := setupList(t)
	additionalURL := "http://lan-host.local:8080/info.json"
	custom := rel
	custom.Version = "20250916-174"
	transport.additional = map[string]registry.Releases{additionalURL: {custom}}
	output := executeList(t, "unoq", "--os", "debian", "--additional-url", additionalURL)
	sections := strings.Split(output, "\n\n")
	require.GreaterOrEqual(t, len(sections), 2)
	require.Contains(t, sections[0], "ARDUINO OFFICIAL")
	require.Contains(t, sections[0], "https://downloads.arduino.cc/debian-im/Stable/info.json")
	require.Contains(t, sections[0], rel.Version)
	require.NotContains(t, sections[0], custom.Version)
	require.Contains(t, sections[1], "UNOFFICIAL / UNVALIDATED")
	require.Contains(t, sections[1], additionalURL)
	require.Contains(t, sections[1], custom.Version)
	require.NotContains(t, sections[1], rel.Version)
	require.NotContains(t, output, "https://images.example/image.tar.zst", "headings must identify indexes, not archive hosts")
	require.Contains(t, output, "LATEST is calculated across all sources")
	require.Len(t, transport.requests, 3)
}

func TestListSourceHeadingsDoNotExposeCredentials(t *testing.T) {
	result := listResult{showSources: true, Releases: []listRelease{
		{Board: "unoq", Os: "debian", Version: "one", SourceURL: "https://user:secret@example.com/info.json?token=private"},
		{Board: "unoq", Os: "debian", Version: "two", SourceURL: "https://user:secret@example.com/info.json?token=other"},
	}}
	output := result.String()
	require.Contains(t, output, "SOURCE 1")
	require.Contains(t, output, "SOURCE 2")
	require.Contains(t, output, "https://example.com/info.json?[query redacted]")
	require.NotContains(t, output, "user:")
	require.NotContains(t, output, "secret")
	require.NotContains(t, output, "token=")
	require.NotContains(t, output, "private")
}

func TestListResultJSONIncludesSourceMetadata(t *testing.T) {
	result := listResult{Releases: []listRelease{
		{Version: "cached", SourceURL: "https://downloads.arduino.cc/debian-im/Stable/info.json", Official: true},
		{Version: "not-cached", SourceURL: "http://lan-host.local:8080/info.json"},
	}}
	data, err := json.Marshal(result.Data())
	require.NoError(t, err)
	var decoded struct {
		Releases []struct {
			Version   string `json:"version"`
			SourceURL string `json:"source_url"`
			Official  *bool  `json:"official"`
		} `json:"releases"`
	}
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Len(t, decoded.Releases, 2)
	for i, release := range decoded.Releases {
		require.Equal(t, result.Releases[i].SourceURL, release.SourceURL)
		require.NotNil(t, release.Official, "official must be present even when false")
		require.Equal(t, result.Releases[i].Official, *release.Official)
	}
}
