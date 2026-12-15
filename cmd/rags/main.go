package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/chenshao/rags/internal/app"
	"github.com/chenshao/rags/internal/bundle"
	"github.com/chenshao/rags/internal/client"
	"github.com/chenshao/rags/internal/config"
	"github.com/chenshao/rags/internal/embedder"
	"github.com/chenshao/rags/internal/indexer"
	"github.com/chenshao/rags/internal/project"
	"github.com/chenshao/rags/internal/publicrepo"
	"github.com/chenshao/rags/internal/server"
	"github.com/chenshao/rags/internal/vectordb"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{
		Use:   "rags",
		Short: "Local Semantic Index System — semantic search over your project files",
		Long: `rags is a local-first CLI tool that adds semantic (meaning-based) search
to your project files. It uses:

  • Qdrant (vector database) — stores embeddings locally at http://localhost:6333
  • SiliconFlow API — bge-m3 model for text embeddings, bge-reranker-v2-m3 for reranking

== Quick Start ==

  1. rags init        Create a .rags project (edit config, then rags update to index)
  2. rags grep "..."   Search with natural language
  3. rags update       Build or refresh the index after file or config changes
  4. rags export       Pack the project directory and its index for another machine
     rags import       Restore that directory, including .rags, without re-embedding

== Project discovery & directory scope ==

  grep, update, files, and config walk up parent directories to find .rags.
  You can run them from any subdirectory inside a project.

  grep scopes search to the current directory (like rg): cd into a subfolder
  to search only that folder and its children. Works for private and public repos.

== Configuration ==

  Global:  ~/.rags/settings.yaml   (API keys, Qdrant URL, model names)
           ~/.rags/projects.yaml   (registry of all initialized projects)
  Local:   .rags/config.yaml       (project paths, exclude rules, chunk settings)
           .rags/state.json        (file hash manifest for incremental updates)

== How It Works ==

  init:   walk files → chunk into paragraphs → embed with bge-m3 → upsert to Qdrant
  grep:   embed query → Qdrant vector search (top50) → rerank (top10) → print top5
  update: scan files → compare hashes → add/modify/delete chunks → cross-project GC

  Searching is semantic — "如何配置 OTA 分区" can match flash layout docs even
  when those exact words never appear in the text.`,
	}

	root.AddCommand(initCmd())
	root.AddCommand(updateCmd())
	root.AddCommand(grepCmd())
	root.AddCommand(showCmd())
	root.AddCommand(filesCmd())
	root.AddCommand(configCmd())
	root.AddCommand(projectsCmd())
	root.AddCommand(exportCmd())
	root.AddCommand(importCmd())
	root.AddCommand(serveCmd())
	root.AddCommand(dockerInitCmd())

	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

func initCmd() *cobra.Command {
	var public bool
	var publicName string

	cmd := &cobra.Command{
		Use:   "init [PATH]",
		Short: "Create a .rags project (indexing happens on update)",
		Long: `Initialize rags in the current directory or PATH. This will:

  1. Check/create ~/.rags/settings.yaml (interactive first-time setup for API key)
  2. Create .rags/config.yaml with default chunk settings (800 chars, 150 overlap)
  3. Create a Qdrant collection named rags_<project_name>
  4. Register the project in ~/.rags/projects.yaml

  No embedding runs during init. Edit .rags/config.yaml and ~/.rags/settings.yaml
  (chunk size, overlap, embedding model, etc.), then run rags update to build the index.

Public mode (root only):

  sudo rags init --public [--name NAME] [PATH]

  Creates a shared repository under /srv/rags/<name>, writes public metadata into
  .rags/config.yaml, and installs a systemd service. Run sudo rags update after
  tuning config to embed documents.

  Re-running init after deleting .rags automatically reclaims the previous Qdrant
  collection for this path (no manual curl DELETE needed).

Default exclude list: .git .rags node_modules __pycache__ .venv vendor .idea .vscode

Examples:
  rags init && vim .rags/config.yaml && rags update
  sudo rags init --public --name bk7258-docs /path/to/docs
  cd /srv/rags/bk7258-docs && sudo rags update`,

		Example: `  rags init
  sudo rags init --public
  sudo rags init --public --name bk7258-docs /path/to/docs`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sourcePath, err := resolveInitSourcePath(args)
			if err != nil {
				return err
			}

			if public {
				settings, err := loadSettingsForPublicInit()
				if err != nil {
					return err
				}
				vdb := vectordb.NewClient(settings.Qdrant.URL)
				_, err = publicrepo.Init(publicrepo.InitOptions{
					Name:       publicName,
					SourcePath: sourcePath,
					Settings:   settings,
					VDB:        vdb,
				})
				return err
			}

			cwd := sourcePath
			if config.HasRagsProject(cwd) {
				return fmt.Errorf("rags project already exists in %s", cwd)
			}

			settings, err := config.LoadSettings()
			if err != nil {
				return fmt.Errorf("load settings: %w", err)
			}
			if settings.Embedding.APIKey == "" {
				settings = promptSettings(settings)
				if err := config.SaveSettings(settings); err != nil {
					return fmt.Errorf("save settings: %w", err)
				}
			}

			projectName := filepath.Base(cwd)
			absCwd, _ := filepath.Abs(cwd)
			collectionName := config.CollectionNameForPath(absCwd, projectName)

			vdb := vectordb.NewClient(settings.Qdrant.URL)

			if err := project.ReclaimResourcesForPath(absCwd, collectionName, vdb); err != nil {
				return fmt.Errorf("reclaim previous resources: %w", err)
			}

			if err := vdb.EnsureCollection(collectionName, config.EmbeddingVectorSize(settings.Embedding)); err != nil {
				return fmt.Errorf("create collection: %w", err)
			}

			pcfg := config.DefaultProjectConfig(projectName)
			pcfg.Collection = collectionName
			if err := config.SaveProjectConfig(cwd, pcfg); err != nil {
				return fmt.Errorf("save project config: %w", err)
			}

			if err := config.RegisterProject(config.ProjectEntry{
				Name:       projectName,
				Path:       absCwd,
				Collection: collectionName,
			}); err != nil {
				return fmt.Errorf("register project: %w", err)
			}

			fmt.Printf("✓ Project '%s' initialized\n", projectName)
			fmt.Printf("  Collection: %s\n", collectionName)
			printInitNextSteps("rags update")
			return nil
		},
	}

	cmd.Flags().BoolVar(&public, "public", false, "Create a shared public repository under /srv/rags/<name> (requires root)")
	cmd.Flags().StringVar(&publicName, "name", "", "Public repository name (default: derived from source folder name)")
	return cmd
}

func updateCmd() *cobra.Command {
	var workers int
	var scopes []string
	var hooksDir string

	cmd := &cobra.Command{
		Use:   "update",
		Args:  cobra.NoArgs,
		Short: "Incrementally sync the index with file changes",
		Long: `Scan the project for file changes and update only what's needed:

  1. Walk configured paths, compute SHA256 hash of each file
  2. Compare against .rags/state.json to detect: new / modified / deleted files
  3. Deleted files → delete all chunks from Qdrant by file_path filter
     (includes files removed from disk and orphan vectors not tracked in state)
  4. New & modified files → re-chunk, re-embed, upsert (file-level invalidation)
  5. Update .rags/state.json with new hashes
  6. Cross-project GC: check ~/.rags/projects.yaml, if any registered project
     directory no longer exists, delete its Qdrant collection and unregister it

  Only files that actually changed are re-indexed. Unchanged files are skipped.

  Walks up to find .rags from the current directory. By default the whole project is updated.
  Repeat --scope for project-relative directories. Scoped updates skip global GC.
  Optional hooks run under the update lock before scanning. Explicit scopes
  take precedence over the directories requested by hooks.

Examples:
  rags update                        Update current project incrementally
  cd project/subdir && rags update   Same — updates the whole project`,

		Example: "  rags update --scope docs --scope notes\n  rags update --hooks-dir ~/.config/rags/update.d",
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get current directory: %w", err)
			}

			projectRoot, _, err := resolveProjectContext(cwd)
			if err != nil {
				return err
			}

			pcfg, err := config.LoadProjectConfig(projectRoot)
			if err != nil {
				return fmt.Errorf("not a rags project (run 'rags init' first): %w", err)
			}
			if err := server.RequireRootForPublicWrite(pcfg); err != nil {
				return err
			}

			settings, err := loadSettingsForProject(pcfg)
			if err != nil {
				var dockerHint *config.DockerHostUpdateError
				if errors.As(err, &dockerHint) {
					cmd.SilenceUsage = true
					return err
				}
				return fmt.Errorf("load settings: %w", err)
			}

			if settings.Embedding.APIKey == "" {
				return fmt.Errorf("no API key configured. Run 'rags init' first or edit ~/.rags/settings.yaml")
			}

			collectionName, err := config.ResolveCollection(projectRoot, pcfg)
			if err != nil {
				return fmt.Errorf("resolve collection: %w", err)
			}

			lock, err := project.LockUpdate(projectRoot)
			if err != nil {
				return err
			}
			defer lock.Close()
			requested, err := project.RunUpdateHooks(projectRoot, hooksDir)
			if err != nil {
				return err
			}
			if len(scopes) == 0 {
				scopes = requested
			}
			pcfg, scope, err := indexer.LimitScan(projectRoot, pcfg, scopes)
			if err != nil {
				return err
			}

			// Load current state
			state, err := config.LoadProjectState(projectRoot)
			if err != nil {
				return fmt.Errorf("load state: %w", err)
			}

			// Create clients
			vdb := vectordb.NewClient(settings.Qdrant.URL)
			emb := embedder.NewClient(settings.Embedding.BaseURL, settings.Embedding.APIKey, settings.Embedding.Model, settings.Embedding.Dimensions)
			idx := indexer.New(vdb, emb)

			// Scan files
			fmt.Println("Scanning files...")
			files, err := idx.ScanFiles(projectRoot, pcfg)
			if err != nil {
				return fmt.Errorf("scan: %w", err)
			}

			exists, err := vdb.CollectionExists(collectionName)
			if err != nil {
				return err
			}
			indexed := make(map[string]string)
			if exists {
				prefixes := scope
				if len(prefixes) == 0 {
					prefixes = indexer.Scope{""}
				}
				for _, prefix := range prefixes {
					entries, err := vdb.IndexedFiles(collectionName, pcfg.Name, prefix)
					if err != nil {
						return fmt.Errorf("read indexed files: %w", err)
					}
					maps.Copy(indexed, entries)
				}
			} else if len(scope) > 0 && len(state.Files) > 0 {
				return fmt.Errorf("collection missing; run a full update to restore the project")
			} else {
				state.Files = make(map[string]string)
			}

			scopedState := scope.DiffState(state, indexed, files)
			newFiles, modifiedFiles, skippedFiles, deletedFiles := indexer.ComputeDiff(files, scopedState)

			fmt.Printf("  %d new, %d modified, %d removed, %d unchanged\n",
				len(newFiles), len(modifiedFiles), len(deletedFiles), len(skippedFiles))
			for _, f := range skippedFiles {
				fmt.Printf("  skip %s\n", f.RelPath)
			}

			// Handle deleted files
			if exists && len(deletedFiles) > 0 {
				fmt.Printf("Removing %d files...\n", len(deletedFiles))
				if err := idx.DeleteFiles(collectionName, pcfg.Name, deletedFiles); err != nil {
					return fmt.Errorf("delete files: %w", err)
				}
				for _, path := range deletedFiles {
					delete(state.Files, path)
				}
				if err := config.SaveProjectState(projectRoot, state); err != nil {
					return fmt.Errorf("save state after delete: %w", err)
				}
			}

			// Index new files
			toIndex := append(newFiles, modifiedFiles...)
			if len(toIndex) > 0 {
				if len(scope) == 0 && project.NeedsFullReindexReset(state, len(files), len(toIndex)) {
					if err := project.ResetCollection(vdb, collectionName); err != nil {
						return err
					}
				}
				if err := vdb.EnsureCollection(collectionName, config.EmbeddingVectorSize(settings.Embedding)); err != nil {
					return fmt.Errorf("ensure collection: %w", err)
				}
				if workers <= 0 {
					workers = indexer.DefaultIndexWorkers()
				}
				fmt.Printf("Indexing %d files (%d workers)...\n", len(toIndex), workers)

				var stateMu sync.Mutex
				saveFile := func(f indexer.FileInfo) error {
					stateMu.Lock()
					defer stateMu.Unlock()
					if state.Files == nil {
						state.Files = make(map[string]string)
					}
					state.Files[f.RelPath] = f.Hash
					return config.SaveProjectState(projectRoot, state)
				}

				if err := idx.IndexFiles(projectRoot, collectionName, pcfg.Name, toIndex, pcfg.Index.ChunkSize, pcfg.Index.Overlap, workers, saveFile); err != nil {
					return fmt.Errorf("index files: %w", err)
				}
			} else if len(skippedFiles) > 0 {
				fmt.Println("Nothing to index.")
			}

			// Each successful deletion and file write has been checkpointed.
			if len(scope) > 0 {
				fmt.Println("✓ Scoped update complete")
				return nil
			}
			if !exists && len(files) == 0 {
				if err := config.SaveProjectState(projectRoot, state); err != nil {
					return err
				}
			}

			// Cross-project GC
			fmt.Println("Running cross-project GC...")
			cleaned, err := project.GarbageCollect(vdb)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Warning: GC error: %v\n", err)
			}
			for _, name := range cleaned {
				fmt.Printf("  Cleaned orphan project '%s'\n", name)
			}

			fmt.Println("✓ Update complete")
			return nil
		},
	}

	cmd.Flags().StringArrayVar(&scopes, "scope", nil, "Update a project-relative subdirectory (repeatable)")
	cmd.Flags().StringVar(&hooksDir, "hooks-dir", os.Getenv("RAGS_UPDATE_HOOKS_DIR"), "Directory of trusted pre-update .sh and .py scripts")
	cmd.Flags().IntVar(&workers, "workers", 0, "Parallel indexing workers (default: RAGS_INDEX_WORKERS or min(8, NumCPU))")
	return cmd
}

func grepCmd() *cobra.Command {
	var topK int
	var keywords []string
	var dedup, explore, jsonOutput bool

	cmd := &cobra.Command{
		Use:   "grep [query]",
		Short: "Semantic search — find files by meaning, not exact words",
		Long: `Search indexed files using natural language. The pipeline:

  1. Embed the query with the configured embedding model (default Qwen3-Embedding-8B)
  2. Qdrant cosine-similarity search → top 50 candidate chunks
  3. Optional reranker (default bge-reranker-v2-m3) → refined top results

Read hit content locally with rags show. The optional share_url is for human citations.
Use the original when the user requests it or the local text omits necessary material (e.g. a diagram).

== Directory scope ==

  Walks up parent directories to find .rags — no need to cd to the project root.
  Search is scoped to the current directory, like rg or grep in a tree:

    cd project/              → search entire project
    cd project/已完成/       → search only files under 已完成/

  Works for private repos and public repos (remote search server).

This is SEMANTIC search — ask in natural language; exact keywords are not required.

== Query Reformulation Tips ==

Semantic search works best when you describe the MEANING, not exact terms.
For complex searches, use -k to break the question into orthogonal aspects.
Each keyword searches independently, then results are merged (best score wins).

  ✅ Good:  rags grep "BK7258 如何进入 ATE 测试模式"
            rags grep "哈基米是什么梗" -k "来源" -k "为什么火"
            rags grep -k "GPIO 配置" -k "中断处理"
  ❌ Bad:   rags grep "OTA + flash"              (use natural language, not operators)
            rags grep "配置"                      (too short, no semantic context)

Flags:
  -k, --keyword       Additional keyword to search (repeatable). Each keyword
                      is embedded and searched independently, then merged.
  -n, --top int       Number of results to return (default 5)
  -d, --dedup         Only show best chunk per file (useful for overview)
  -e, --explore       Show agent-friendly reading path with categories

Examples:
  rags grep "如何烧录固件"                 Top 5 results
  rags grep "哈基米" -n 10                 Top 10 results
  cd docs/api && rags grep "OTA 分区"      Search only under docs/api/
  rags grep "启动流程" -d -n 8             Best chunk per file
  rags grep "模块架构" -e -n 10            Agent reading path
  rags grep "电源管理" -k "功耗" -k "休眠"  Multi-keyword merged search
  rags grep -k "WiFi 配网" -k "BLE 配对"   Pure keyword search (no main query)`,

		Example: `  rags grep "如何烧录固件"
  rags grep "哈基米" -n 10
  cd docs/api && rags grep "OTA 分区"
  rags grep "启动流程" -d -n 8
  rags grep "模块架构" -e
  rags grep "电源管理" -k "功耗" -k "休眠"
  rags grep -k "WiFi 配网" -k "BLE 配对"`,
		Args: cobra.MinimumNArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Build query list: positional arg + -k flags
			var queries []string
			if len(args) > 0 && args[0] != "" {
				queries = append(queries, args[0])
			}
			queries = append(queries, keywords...)

			if len(queries) == 0 {
				return fmt.Errorf("no query provided: use a positional query or -k flag(s)")
			}

			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get current directory: %w", err)
			}

			projectRoot, pathPrefix, err := resolveProjectContext(cwd)
			if err != nil {
				return err
			}

			pcfg, err := config.LoadProjectConfig(projectRoot)
			if err != nil {
				return fmt.Errorf("not a rags project: %w", err)
			}

			if pcfg.IsPublic() && pcfg.Public != nil {
				response, err := client.RemoteSearch(pcfg.Public.Endpoint, client.SearchRequest{
					IncludeHits: true,
					Queries:     queries,
					TopK:        topK,
					Dedup:       dedup,
					Explore:     explore,
					PathPrefix:  pathPrefix,
				})
				if err != nil {
					return err
				}
				if response.Hits == nil {
					if jsonOutput {
						return fmt.Errorf("public server needs an update to support --json")
					}
					fmt.Print(response.Output)
					return nil
				}
				return printHits(cmd, projectRoot, pcfg, *response.Hits, queries[0], explore, jsonOutput)
			}

			settings, err := config.LoadSettings()
			if err != nil {
				return fmt.Errorf("load settings: %w", err)
			}
			if settings.Embedding.APIKey == "" {
				return fmt.Errorf("no API key configured")
			}

			result, err := app.RunSearch(pcfg, settings, app.SearchOptions{
				ProjectRoot: projectRoot,
				Queries:     queries,
				TopK:        topK,
				Dedup:       dedup,
				Explore:     explore,
				PathPrefix:  pathPrefix,
			})
			if err != nil {
				return err
			}
			return printHits(cmd, projectRoot, pcfg, result.Hits, queries[0], explore, jsonOutput)
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print search hits as a JSON array")
	cmd.Flags().IntVarP(&topK, "top", "n", 5, "Number of top results to return")
	cmd.Flags().StringArrayVarP(&keywords, "keyword", "k", nil, "Additional keyword to search (repeatable, merged with main query)")
	cmd.Flags().BoolVarP(&dedup, "dedup", "d", false, "Only show best chunk per file")
	cmd.Flags().BoolVarP(&explore, "explore", "e", false, "Show agent-friendly reading path with categories")
	return cmd
}

func filesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "files",
		Short: "List all indexed files with their current hashes",
		Long: `Read .rags/state.json and display every file tracked in the index.
Shows relative path and the first 8 characters of the SHA256 hash.

Walks up to find .rags. When run from a subdirectory, lists only files
under the current directory (same scope rule as grep).

Use this to verify what's in the index, or before running rags update
to see what will be checked.

Examples:
  rags files                          List indexed files
  cd project/已完成 && rags files     List files under 已完成/`,
		Example: "  rags files",
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get current directory: %w", err)
			}

			projectRoot, pathPrefix, err := resolveProjectContext(cwd)
			if err != nil {
				return err
			}

			state, err := config.LoadProjectState(projectRoot)
			if err != nil {
				return fmt.Errorf("not a rags project: %w", err)
			}

			if len(state.Files) == 0 {
				fmt.Println("No indexed files.")
				return nil
			}

			count := 0
			for path, hash := range state.Files {
				if pathPrefix != "" && !strings.HasPrefix(path, pathPrefix) {
					continue
				}
				fmt.Printf("  %s  (%s)\n", path, hash[:8])
				count++
			}
			fmt.Printf("\nTotal: %d files\n", count)
			return nil
		},
	}
}

func configCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Show current global and project configuration",
		Long: `Display:

  Global (~/.rags/settings.yaml):
    • Qdrant URL, embedding model, rerank model
    • API keys are masked (first 4 + last 4 characters)

  Project (.rags/config.yaml, if in a rags project):
    • Project name, scanned paths, exclude patterns
    • Chunk size and overlap settings
    • Current search scope when run from a subdirectory

  Walks up to find .rags from the current directory.

Examples:
  rags config                         Show all configuration`,
		Example: "  rags config",
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get current directory: %w", err)
			}

			// Global settings
			settings, err := config.LoadSettings()
			if err != nil {
				return fmt.Errorf("load settings: %w", err)
			}

			fmt.Println("── Global (~/.rags/settings.yaml) ──")
			fmt.Printf("  Qdrant URL:       %s\n", settings.Qdrant.URL)
			fmt.Printf("  Embedding model:  %s\n", settings.Embedding.Model)
			fmt.Printf("  Vector dimension: %d\n", config.EmbeddingVectorSize(settings.Embedding))
			fmt.Printf("  Embedding API:    %s\n", maskKey(settings.Embedding.APIKey))
			if settings.Rerank != nil {
				fmt.Printf("  Rerank model:     %s\n", settings.Rerank.Model)
				fmt.Printf("  Rerank API:       %s\n", maskKey(settings.Rerank.APIKey))
			} else {
				fmt.Println("  Rerank:           (disabled)")
			}
			fmt.Println()

			// Project config
			projectRoot, pathPrefix, err := resolveProjectContext(cwd)
			if err == nil {
				pcfg, err := config.LoadProjectConfig(projectRoot)
				if err == nil {
					fmt.Println("── Project (.rags/config.yaml) ──")
					fmt.Printf("  Root:       %s\n", projectRoot)
					if pathPrefix != "" {
						fmt.Printf("  Scope:      %s\n", pathPrefix)
					}
					fmt.Printf("  Name:       %s\n", pcfg.Name)
					fmt.Printf("  Mode:       %s\n", pcfg.Mode)
					if pcfg.IsPublic() && pcfg.Public != nil {
						fmt.Printf("  Repo root:  %s\n", pcfg.Public.RepoRoot)
						fmt.Printf("  Docs root:  %s\n", pcfg.Public.DocsRoot)
						fmt.Printf("  Endpoint:   %s\n", pcfg.Public.Endpoint)
						fmt.Printf("  Service:    %s\n", pcfg.Public.Service)
						fmt.Printf("  Collection: %s\n", pcfg.Public.Collection)
					}
					fmt.Printf("  Paths:      %v\n", pcfg.Paths)
					fmt.Printf("  Exclude:    %v\n", pcfg.Exclude)
					fmt.Printf("  Chunk size: %d\n", pcfg.Index.ChunkSize)
					fmt.Printf("  Overlap:    %d\n", pcfg.Index.Overlap)
				}
			} else {
				fmt.Println("(no rags project in current directory)")
			}

			return nil
		},
	}
}

func projectsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "projects",
		Short: "List all registered rags projects and their status",
		Long: `Read ~/.rags/projects.yaml and display every registered project.
Shows project name, existence status (✓ or ✗ missing), collection name, and path.

Projects are auto-registered on rags init and auto-removed by cross-project GC
when their directories are deleted and another project runs rags update.

Examples:
  rags projects                       List all projects
  rags projects                       (check which projects exist)
  rags projects                       (find orphaned projects to clean up)`,
		Example: "  rags projects",
		RunE: func(cmd *cobra.Command, args []string) error {
			registry, err := config.LoadRegistry()
			if err != nil {
				return fmt.Errorf("load registry: %w", err)
			}

			if len(registry.Projects) == 0 {
				fmt.Println("No registered projects.")
				return nil
			}

			for _, p := range registry.Projects {
				exists := "✓"
				if _, err := os.Stat(p.Path); os.IsNotExist(err) {
					exists = "✗ (missing)"
				}
				fmt.Printf("  %-20s  %s  %-30s  %s\n", p.Name, exists, p.Collection, p.Path)
			}
			fmt.Printf("\nTotal: %d projects\n", len(registry.Projects))
			return nil
		},
	}
}

func exportCmd() *cobra.Command {
	var output string
	var force bool

	cmd := &cobra.Command{
		Use:   "export",
		Short: "Package this project's index for another machine",
		Long: `Write a .ragsbundle for the project found from the current directory.

The bundle is a complete copy of that directory: the original files, .rags
(config and the file index), and the Qdrant snapshot. It does not contain
API keys or this machine's absolute path. Import recreates the directory
on another machine and does not call the embedding API.

Every file under the project directory is packed, not only the embedded ones.
Indexed files must still match .rags/state.json. Run rags update first if
those files changed after the last index.

The embedding model and vector size come from ~/.rags/settings.yaml and the
live collection. The other machine must query with that same model.

Examples:
  rags export
  rags export -o ~/backups/novel.ragsbundle
  rags export -o ~/backups/novel.ragsbundle --force`,
		Example: "  rags export -o novel.ragsbundle",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get current directory: %w", err)
			}
			projectRoot, _, err := resolveProjectContext(cwd)
			if err != nil {
				return err
			}
			pcfg, err := config.LoadProjectConfig(projectRoot)
			if err != nil {
				return fmt.Errorf("not a rags project (run 'rags init' first): %w", err)
			}
			if output == "" {
				output = filepath.Join(cwd, bundle.DefaultBundleFile(pcfg.Name))
			}

			settings, err := config.LoadSettings()
			if err != nil {
				if os.IsNotExist(err) {
					return fmt.Errorf("no ~/.rags/settings.yaml; export records the embedding model from that file")
				}
				return fmt.Errorf("load settings: %w", err)
			}
			if settings.Qdrant.URL == "" {
				settings.Qdrant.URL = config.DefaultSettings().Qdrant.URL
			}

			_, err = bundle.Export(vectordb.NewClient(settings.Qdrant.URL), settings, bundle.ExportOptions{
				ProjectRoot: projectRoot,
				OutputPath:  output,
				Force:       force,
				Stdout:      os.Stdout,
			})
			return err
		},
	}

	cmd.Flags().StringVarP(&output, "output", "o", "", "Bundle file to write (default: <project>.ragsbundle in the current directory)")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite the output file if it already exists")
	return cmd
}

func importCmd() *cobra.Command {
	var dest string
	var force bool

	cmd := &cobra.Command{
		Use:   "import BUNDLE",
		Short: "Restore an exported index onto this machine",
		Long: `Recreate a project directory from a .ragsbundle.

The destination becomes a complete copy of the exported directory, including
the original files and .rags. Qdrant vectors are uploaded unchanged. Relative
file paths inside the index are not rewritten. The command does not call the
embedding API.

The destination defaults to the current directory. It is created when missing.
An existing non-empty directory is left untouched unless --force is set.
The directory can live at a different absolute path from the machine that
exported the bundle. rags registers that new path and drops the old one, so
a later rags update does not treat the old directory as deleted and remove
the collection.

Do not run rags init on the destination. Init would create an empty collection
from the new path.

~/.rags/settings.yaml must use the same embedding model and vector size as the
bundle before rags grep. Query text is still embedded at search time. Pass
--force to restore anyway when the local model does not match.

Examples:
  rags import novel.ragsbundle
  rags import novel.ragsbundle --path /data/docs
  rags import novel.ragsbundle --force`,
		Example: "  rags import novel.ragsbundle",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if dest == "" {
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("get current directory: %w", err)
				}
				dest = cwd
			}

			settings, err := config.LoadSettings()
			settingsPresent := true
			if err != nil {
				if os.IsNotExist(err) {
					settings = config.DefaultSettings()
					settingsPresent = false
				} else {
					return fmt.Errorf("load settings: %w", err)
				}
			}
			if settings.Qdrant.URL == "" {
				settings.Qdrant.URL = config.DefaultSettings().Qdrant.URL
			}

			_, err = bundle.Import(vectordb.NewClient(settings.Qdrant.URL), settings, bundle.ImportOptions{
				BundlePath:      args[0],
				DestPath:        dest,
				Force:           force,
				SettingsPresent: settingsPresent,
				Stdout:          os.Stdout,
			})
			return err
		},
	}

	cmd.Flags().StringVar(&dest, "path", "", "Directory to recreate (default: current directory)")
	cmd.Flags().BoolVar(&force, "force", false, "Replace an existing collection, .rags config, or registry name; allow an embedding model mismatch")
	return cmd
}

func resolveProjectContext(cwd string) (projectRoot string, pathPrefix string, err error) {
	projectRoot, err = config.FindProjectRoot(cwd)
	if err != nil {
		return "", "", err
	}
	pathPrefix, err = config.SearchPathPrefix(projectRoot, cwd)
	if err != nil {
		return "", "", err
	}
	return projectRoot, pathPrefix, nil
}

func serveCmd() *cobra.Command {
	var name string

	cmd := &cobra.Command{
		Use:    "serve",
		Short:  "Run the public rags search server (systemd or Docker)",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if name == "" {
				name = os.Getenv("RAGS_NAME")
			}
			if name == "" {
				return fmt.Errorf("--name or RAGS_NAME is required")
			}

			repoRoot := os.Getenv("RAGS_REPO_ROOT")
			if repoRoot == "" {
				repoRoot = config.PublicRepoPath(name)
			}
			pcfg, err := config.LoadProjectConfig(repoRoot)
			if err != nil {
				return fmt.Errorf("load public repo config: %w", err)
			}
			settings, err := loadSettingsForServe(pcfg)
			if err != nil {
				return err
			}
			if settings.Embedding.APIKey == "" {
				return fmt.Errorf("no API key configured for serve")
			}

			srv, err := server.New(repoRoot, pcfg, settings)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.Run(ctx)
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Public repository name")
	return cmd
}

func dockerInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "docker-init",
		Short:  "Initialize a public repository for Docker Compose (internal)",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := os.Getenv("RAGS_NAME")
			if name == "" {
				return fmt.Errorf("RAGS_NAME is required")
			}

			port := 18787
			if v := os.Getenv("RAGS_PORT"); v != "" {
				p, err := parsePort(v)
				if err != nil {
					return fmt.Errorf("invalid RAGS_PORT: %w", err)
				}
				port = p
			}

			publicHost := os.Getenv("RAGS_PUBLIC_HOST")
			if publicHost == "" {
				publicHost = "127.0.0.1"
			}

			docsPath := os.Getenv("DOCS_PATH")
			if docsPath == "" {
				docsPath = config.DockerDocsRoot
			}

			settingsDir := os.Getenv("RAGS_SETTINGS_DIR")
			if settingsDir == "" {
				settingsDir = config.DockerSettingsDir
			}

			settings, err := config.WriteSettingsFromEnv(settingsDir)
			if err != nil {
				return err
			}

			vdb := vectordb.NewClient(settings.Qdrant.URL)
			_, err = publicrepo.InitDocker(publicrepo.DockerInitOptions{
				Name:        name,
				DocsPath:    docsPath,
				PublicHost:  publicHost,
				Port:        port,
				Settings:    settings,
				SettingsDir: settingsDir,
				VDB:         vdb,
			})
			return err
		},
	}
}

func parsePort(s string) (int, error) {
	var port int
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &port)
	if err != nil || port <= 0 || port > 65535 {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	return port, nil
}

func loadSettingsForServe(pcfg config.ProjectConfig) (config.GlobalSettings, error) {
	if dir := os.Getenv("RAGS_SETTINGS_DIR"); dir != "" {
		return config.LoadSettingsFromDir(dir)
	}
	if pcfg.Public != nil && pcfg.Public.SettingsDir != "" {
		settings, err := config.LoadSettingsFromDir(pcfg.Public.SettingsDir)
		if err == nil && settings.Embedding.APIKey != "" {
			return settings, nil
		}
		if pcfg.Public.Deploy == config.DeployDocker {
			if hint := config.MissingDockerSettings(pcfg.Public.SettingsDir, err); hint != err {
				return config.GlobalSettings{}, hint
			}
		}
	}
	if pcfg.Public != nil && pcfg.Public.Deploy == config.DeployDocker {
		settings, err := config.LoadSettingsFromDir(config.DockerSettingsDir)
		if hint := config.MissingDockerSettings(config.DockerSettingsDir, err); hint != err {
			return config.GlobalSettings{}, hint
		}
		return settings, err
	}
	return config.LoadRootSettings()
}

func resolveInitSourcePath(args []string) (string, error) {
	if len(args) == 1 {
		return filepath.Abs(args[0])
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get current directory: %w", err)
	}
	return filepath.Abs(cwd)
}

func loadSettingsForPublicInit() (config.GlobalSettings, error) {
	settings, err := config.LoadRootSettings()
	if err != nil {
		return config.GlobalSettings{}, fmt.Errorf("load root settings: %w", err)
	}
	if settings.Embedding.APIKey == "" {
		return config.GlobalSettings{}, fmt.Errorf("no API key in %s/settings.yaml; configure SiliconFlow credentials for root first", filepath.Join(config.RootHome, config.RagsDir))
	}
	return settings, nil
}

func loadSettingsForProject(pcfg config.ProjectConfig) (config.GlobalSettings, error) {
	if pcfg.IsPublic() && pcfg.Public != nil {
		if pcfg.Public.Deploy == config.DeployDocker && pcfg.Public.SettingsDir != "" {
			settings, err := config.LoadSettingsFromDir(pcfg.Public.SettingsDir)
			if hint := config.MissingDockerSettings(pcfg.Public.SettingsDir, err); hint != err {
				return config.GlobalSettings{}, hint
			}
			return settings, err
		}
		return config.LoadRootSettings()
	}
	return config.LoadSettings()
}

// --- helpers ---

func printInitNextSteps(updateCmd string) {
	fmt.Println()
	fmt.Println("Edit .rags/config.yaml (chunk size, overlap, paths) and settings as needed, then run:")
	fmt.Printf("  %s\n", updateCmd)
}

func promptSettings(settings config.GlobalSettings) config.GlobalSettings {
	reader := bufio.NewReader(os.Stdin)

	fmt.Println("── First-time setup ──")

	// Qdrant URL
	fmt.Printf("Qdrant URL [%s]: ", settings.Qdrant.URL)
	input, _ := reader.ReadString('\n')
	input = strings.TrimSpace(input)
	if input != "" {
		settings.Qdrant.URL = input
	}

	// Embedding
	fmt.Printf("Embedding API base URL [%s]: ", settings.Embedding.BaseURL)
	input, _ = reader.ReadString('\n')
	input = strings.TrimSpace(input)
	if input != "" {
		settings.Embedding.BaseURL = input
	}

	fmt.Printf("Embedding model [%s]: ", settings.Embedding.Model)
	input, _ = reader.ReadString('\n')
	input = strings.TrimSpace(input)
	if input != "" {
		settings.Embedding.Model = input
	}

	fmt.Print("API key: ")
	input, _ = reader.ReadString('\n')
	input = strings.TrimSpace(input)
	if input != "" {
		settings.Embedding.APIKey = input
	}

	// Rerank
	fmt.Print("Configure rerank? (y/N): ")
	input, _ = reader.ReadString('\n')
	input = strings.TrimSpace(input)
	if strings.ToLower(input) == "y" {
		rr := &config.RerankConfig{
			Provider: "siliconflow",
			BaseURL:  settings.Embedding.BaseURL,
			APIKey:   settings.Embedding.APIKey,
			Model:    config.DefaultRerankModel,
		}
		fmt.Printf("Rerank model [%s]: ", rr.Model)
		input, _ = reader.ReadString('\n')
		input = strings.TrimSpace(input)
		if input != "" {
			rr.Model = input
		}
		settings.Rerank = rr
	}

	return settings
}

func maskKey(key string) string {
	if key == "" {
		return "(not set)"
	}
	if len(key) <= 8 {
		return strings.Repeat("*", len(key))
	}
	return key[:4] + "****" + key[len(key)-4:]
}
