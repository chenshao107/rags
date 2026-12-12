package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chenshao/rags/internal/client"
	"github.com/chenshao/rags/internal/config"
	"github.com/chenshao/rags/internal/query"
)

func TestReadFromScopedPublicSearch(t *testing.T) {
	root := t.TempDir()
	const path = "资料/-it's #1.md"
	if err := os.Mkdir(filepath.Join(root, "资料"), 0755); err != nil {
		t.Fatal(err)
	}
	article := "## Before\nignore\n## Evidence\ntext\n~~~\n# code\n~~~\n## Next\n"
	if err := os.WriteFile(filepath.Join(root, path), []byte(article), 0644); err != nil {
		t.Fatal(err)
	}
	old := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req client.SearchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if !req.IncludeHits || req.PathPrefix != "资料" {
			t.Errorf("unexpected request: %+v", req)
		}
		if old {
			fmt.Fprint(w, `{"output":"old result"}`)
			return
		}
		hits := []query.Result{{FilePath: path, StartLine: 6, EndLine: 7, Text: "code", Score: 1}}
		json.NewEncoder(w).Encode(client.SearchResponse{Hits: &hits})
	}))
	defer srv.Close()
	cfg := config.DefaultProjectConfig("demo")
	cfg.Mode = config.ModePublic
	cfg.Public = &config.PublicMeta{Endpoint: srv.URL}
	cfg.DocsBaseURL = "https://kb.example/docs"
	if err := config.SaveProjectConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(filepath.Join(root, "资料")); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)

	cmd := grepCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"test", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"share_url":`) {
		t.Fatalf("missing share_url: %s", buf.String())
	}
	var hits []query.Result
	if err := json.Unmarshal(buf.Bytes(), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || !strings.Contains(hits[0].ShareURL, "%231.md") {
		t.Fatalf("bad hits: %+v", hits)
	}
	cmd = showCmd()
	buf.Reset()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"--line", "6", "--", path})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"3-7", "分享给读者：" + hits[0].ShareURL, "## Evidence", "# code"} {
		if !strings.Contains(buf.String(), expected) {
			t.Errorf("missing %q: %s", expected, buf.String())
		}
	}
	old = true
	cmd = grepCmd()
	cmd.SetArgs([]string{"test", "--json"})
	cmd.SilenceUsage = true
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "update") {
		t.Fatalf("expected upgrade error, got %v", err)
	}
}

func TestReadingBoundsAndSource(t *testing.T) {
	lines := make([]string, 120)
	lines[0] = "## Start"
	lines[110] = "## Next"
	a, b := excerpt(lines, 105, true)
	if a != 69 || b != 110 {
		t.Fatalf("range %d:%d", a, b)
	}
	link := frontMatterURL(strings.NewReader("---\nsource_path: https://kb.example/original.pdf\nsource: https://other.example\n---\n"))
	if link != "https://kb.example/original.pdf" {
		t.Fatal(link)
	}
	if _, err := documentPath(t.TempDir(), "../outside"); err == nil {
		t.Fatal("outside path accepted")
	}
}
