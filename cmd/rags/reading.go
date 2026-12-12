package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/chenshao/rags/internal/config"
	"github.com/chenshao/rags/internal/query"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

func printHits(cmd *cobra.Command, root string, cfg config.ProjectConfig, hits []query.Result, search string, explore, asJSON bool) error {
	links := make(map[string]string)
	for i, hit := range hits {
		link, found := links[hit.FilePath]
		if !found {
			link = documentURL(root, hit.FilePath, cfg.DocsBaseURL)
			links[hit.FilePath] = link
		}
		hits[i].ShareURL = link
	}
	out := cmd.OutOrStdout()
	if asJSON {
		if hits == nil {
			hits = []query.Result{}
		}
		return json.NewEncoder(out).Encode(hits)
	}
	if len(hits) == 0 {
		_, err := fmt.Fprintln(out, "No results found.")
		return err
	}
	if explore {
		_, err := fmt.Fprint(out, query.FormatExplore(hits, search))
		return err
	}
	_, err := fmt.Fprintln(out, query.FormatResults(hits))
	return err
}

// Hit paths are relative to the index root, even for a scoped search.
func documentPath(root, name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("expected a project-relative file path: %q", name)
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, name))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("document is outside project: %q", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular file: %q", name)
	}
	return path, nil
}

func webURL(raw string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil
	}
	return u
}

func documentURL(root, name, base string) string {
	if !filepath.IsLocal(name) {
		return ""
	}
	if isMarkdown(name) {
		if path, err := documentPath(root, name); err == nil {
			if file, err := os.Open(path); err == nil {
				defer file.Close()
				if link := frontMatterURL(file); link != "" {
					return link
				}
			}
		}
	}
	if u := webURL(base); u != nil {
		u.Path = strings.TrimRight(u.Path, "/") + "/" + filepath.ToSlash(filepath.Clean(name))
		u.RawPath = ""
		return u.String()
	}
	return ""
}

func frontMatterURL(reader io.Reader) string {
	scanner := bufio.NewScanner(io.LimitReader(reader, 64<<10))
	if !scanner.Scan() || strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\uFEFF")) != "---" {
		return ""
	}
	var header strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if line == "---" || line == "..." {
			var meta struct {
				SourcePath string `yaml:"source_path"`
				Source     string `yaml:"source"`
			}
			if yaml.Unmarshal([]byte(header.String()), &meta) == nil {
				for _, raw := range []string{meta.SourcePath, meta.Source} {
					if u := webURL(raw); u != nil {
						return u.String()
					}
				}
			}
			break
		}
		header.WriteString(line + "\n")
	}
	return ""
}

func isMarkdown(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

func showCmd() *cobra.Command {
	var line int
	cmd := &cobra.Command{
		Use: "show PATH", Short: "Read the section around a hit (PATH is relative to the project root)",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := config.FindProjectRoot(".")
			if err != nil {
				return err
			}
			path, err := documentPath(root, args[0])
			if err != nil {
				return err
			}
			cfg, err := config.LoadProjectConfig(root)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines := strings.SplitAfter(string(data), "\n")
			if lines[len(lines)-1] == "" {
				lines = lines[:len(lines)-1]
			}
			if line < 1 || line > len(lines) {
				return fmt.Errorf("line %d outside document (%d lines)", line, len(lines))
			}
			start, end := excerpt(lines, line-1, isMarkdown(path))
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s:%d-%d\n", args[0], start+1, end)
			for i := start; i < end; i++ {
				fmt.Fprintf(out, "%6d  %s\n", i+1, strings.TrimRight(lines[i], "\r\n"))
			}
			if link := documentURL(root, args[0], cfg.DocsBaseURL); link != "" {
				fmt.Fprintln(out, "分享给读者："+link)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&line, "line", 1, "1-based line from a search hit")
	return cmd
}

// Return a half-open range. Fenced code can contain literal heading markers.
func excerpt(lines []string, hit int, markdown bool) (int, int) {
	start, end := 0, len(lines)
	if markdown {
		var fence string
		for i, raw := range lines {
			s := strings.TrimRight(raw, "\r\n")
			trimmed := strings.TrimLeft(s, " ")
			if len(s)-len(trimmed) > 3 || trimmed == "" {
				continue
			}
			marker := trimmed[0]
			run := len(trimmed) - len(strings.TrimLeft(trimmed, string(marker)))
			if marker == '~' || marker == 96 {
				if fence != "" {
					if strings.HasPrefix(trimmed, fence) && strings.TrimSpace(trimmed[run:]) == "" {
						fence = ""
					}
				} else if run >= 3 {
					fence = trimmed[:run]
				}
				continue
			}
			if fence != "" || marker != '#' || run > 6 || (run < len(trimmed) && trimmed[run] != ' ' && trimmed[run] != '\t') {
				continue
			}
			if i > hit {
				end = i
				break
			}
			start = i
		}
	}
	const window = 41
	if end-start > window {
		start = max(start, min(hit-window/2, end-window))
		end = start + window
	}
	return start, end
}
