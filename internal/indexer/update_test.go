package indexer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/chenshao/rags/internal/config"
	"github.com/chenshao/rags/internal/embedder"
	"github.com/chenshao/rags/internal/vectordb"
)

func TestTrimOldChunksBeforeCheckpoint(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("short"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, failedStep := range []string{"upsert", "trim", "none"} {
		t.Run(failedStep, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/embeddings":
					fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1]}]}`)
				case "/collections/test/points":
					if failedStep == "upsert" {
						http.Error(w, "upsert failed", http.StatusInternalServerError)
					}
				case "/collections/test/points/delete":
					if failedStep == "upsert" {
						t.Error("attempted cleanup after failed upsert")
					}
					var req struct {
						Filter struct {
							Must []struct {
								Key   string
								Match struct{ Value string }
								Range struct{ GTE int }
							}
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
					}
					must := req.Filter.Must
					if len(must) != 3 || must[0].Key != "project" || must[0].Match.Value != "kb" ||
						must[1].Key != "file_path" || must[1].Match.Value != "note.md" ||
						must[2].Key != "chunk_index" || must[2].Range.GTE != 1 {
						t.Errorf("unexpected cleanup filter %+v", must)
					}
					if failedStep == "trim" {
						http.Error(w, "trim failed", http.StatusInternalServerError)
					}
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			idx := New(vectordb.NewClient(server.URL), embedder.NewClient(server.URL, "test", "fake", 1))
			files, err := idx.ScanFiles(root, config.DefaultProjectConfig("kb"))
			if err != nil || len(files) != 1 {
				t.Fatalf("scan: %v %v", files, err)
			}
			files[0].PreviouslyIndexed = true
			saved := false
			err = idx.IndexFiles(root, "test", "kb", files, 800, 150, 1, func(FileInfo) error {
				saved = true
				return nil
			})
			wantSuccess := failedStep == "none"
			if (err == nil) != wantSuccess || saved != wantSuccess {
				t.Fatalf("checkpoint=%v error=%v", saved, err)
			}
		})
	}
}
