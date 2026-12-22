# Semantic File OS

[Türkçe](README.md) | **English**

A Windows-first, zero-Python, local-first semantic file and document search engine.

It silently indexes your documents in the background without sending any data to the cloud or moving files on disk—providing natural-language search across text, PDF, Office files, and images, along with virtual collections, duplicate detection, and optional reversible renaming.

---

## Key Features

- **Zero-Python / Zero-CGO (`CGO_ENABLED=0`) Go Core:** Single-binary backend (`sfos-daemon.exe` / `sfos-cli.exe`) with low memory overhead.
- **Hybrid Search Engine:** Combines SQLite `FTS5` (Turkish diacritic-tolerant BM25) and `sqlite-vec` (384-dim cosine similarity) via Reciprocal Rank Fusion (RRF, $k=60$).
- **Embedded ONNX AI (`pure-onnx/ort`):**
  - Multilingual embeddings: `multilingual-e5-small` (INT8 quantized, asymmetric `"passage: "` / `"query: "` prefixes, mean pooling + L2 normalization).
  - Embedded OCR: PP-OCRv4/v5 Latin (Turkish-capable) for `.png`, `.jpg`, `.jpeg`, `.webp` images and image-only PDF pages (`< 20` selectable characters); images are downscaled to max `1600px` before OCR to cap RAM.
  - Textless image filter: Images/logos yielding `< 15` OCR characters are excluded from vector indexes (`vec_chunks` / `vec_files`) and remain searchable by filename in FTS5.
- **Virtual Collections:** Dynamic semantic folders without moving or renaming files on disk (8 default categories + user-defined collections).
- **Duplicate Detection:** Detects both exact (`BLAKE3` 100%) and semantic near-duplicate (`vec_files` cosine $\ge 0.95$) pairs, with single or multi-select bulk deletion and dismiss actions.
- **Safe Renaming & Undo:**
  - Manual rename shows a live `old_name → new_name` preview before applying.
  - Automatic renaming is **OFF by default** and runs only on folders explicitly opted in by the user. Any folder tree containing `.git`, `package.json`, `go.mod`, `Cargo.toml`, `pyproject.toml`, or source code files is strictly excluded.
  - Every rename is recorded in `rename_history` and can be reverted individually or in bulk.
- **Windows OneDrive Protection:** Skips cloud-only placeholder files (`FILE_ATTRIBUTE_OFFLINE`, `FILE_ATTRIBUTE_RECALL_ON_OPEN`, `FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS`) without triggering network downloads.
- **Desktop App (Tauri v2 + SvelteKit + Tailwind CSS):** System tray integration, `Alt+Space` global shortcut, `Esc` to hide, minimize-to-tray on close, clean sidecar teardown on exit, and built-in **Türkçe / English** UI switcher.
- **Optional Summarize / Compare (Ollama & BYOK):** On-demand local Ollama or OpenAI-compatible API adapter for summarizing a document or comparing 2–5 documents.

---

## Architecture & Repository Layout

```text
semantic-file-os/
├── core/                         # Go core (CGO_ENABLED=0)
│   ├── cmd/
│   │   ├── sfos-daemon/          # Background watcher + local HTTP/SSE API (Tauri sidecar)
│   │   ├── sfos-cli/             # Command-line interface
│   │   └── sfos-chaos-gen/       # Chaos, integrity, search, and load test harness
│   └── internal/
│       ├── ai/onnx/              # pure-onnx/ort embedder, pure-Go Unigram tokenizer, PP-OCRv4/v5
│       ├── ai/llm/               # Optional Ollama & OpenAI-compatible API adapter
│       ├── chunker/              # UTF-8 / Turkish-safe overlapping text chunker
│       ├── intelligence/         # Virtual collection classification, dedup, safe renamer
│       ├── parser/               # Pure-Go .pdf, .docx, .xlsx, .txt/.md and OCR bridge
│       ├── pipeline/             # Bounded worker pool indexer and BLAKE3 move detection
│       ├── server/               # X-SFOS-Token protected local HTTP + SSE API
│       ├── storage/              # SQLite (ncruces/go-sqlite3 WASM) + FTS5 + sqlite-vec + migrations
│       ├── watcher/              # fsnotify + 1000ms debounce + bounded queue + OneDrive guard
│       └── chaos/                # Deterministic corpus generator and 4 test suites
├── app/                          # Tauri v2 + SvelteKit SPA (@sveltejs/adapter-static) + Tailwind CSS
│   ├── src/                      # Desktop UI (TR/EN) and typed API/SSE client
│   └── src-tauri/                # Rust sidecar manager, system tray, global shortcut, bundling
├── models/                       # Model manifest (weights auto-download on first run)
├── scripts/                      # Windows sidecar and onnxruntime.dll packaging script
└── .github/workflows/            # Windows CI (sfos-chaos-gen --small) and Release builder
```

---

## Measured Test Results (`sfos-chaos-gen`)

All figures below were directly measured on Windows using `sfos-chaos-gen --small --seed 42` (300 deterministic files: 30 Turkish ground-truth documents, 20 similar distractor documents, corrupt DOCX/XLSX, 0-byte & encrypted PDFs, textless PNGs, >260-char paths, Turkish/emoji filenames, exclusively locked files, `fake-project/` with `.git`+`package.json`, and `plain-code-app/` without `.git`).

### 1. Search Quality (30 Paraphrased Turkish Queries Across All 300 Files)

Queries avoid verbatim keyword repetition and compete against 20 similar distractors plus the full corpus.

| Engine | Top-1 | Top-5 | Avg. Query Latency |
|---|---:|---:|---:|
| **FTS5 (BM25)** | 14 / 30 (**46.7%**) | 24 / 30 (**80.0%**) | 5.7 – 8.2 ms |
| **Hybrid RRF (FTS5 + ONNX)** | 20 / 30 (**66.7%**) | 24 / 30 (**80.0%**) | 375.0 ms *(incl. CPU query embedding)* |

- Hybrid RRF improves **Top-1 accuracy from 46.7% to 66.7%**, while **Top-5 is 80.0%** in both modes.
- **Note:** The semantic similarity threshold (`0.845`) was not tuned to fit these 30 queries; any future threshold tuning should be validated on a separate query set.

### 2. Indexing & Load Performance

Indexing throughput depends heavily on whether ONNX embedding is enabled or disabled:

| Scenario | Mode | Measured Result |
|---|---|---|
| 300-file corpus (287/294 valid files) | **ONNX off** (`-no-embed -no-ocr`) | **4.07 s** (~70 files/sec) |
| 300-file corpus (287/294 valid files) | **ONNX on** (`multilingual-e5-small-int8`, CPU) | **193 – 195 s** (~1.5 files/sec) |
| Daemon burst load (500 files/sec × 10 s = 5,000 files) | **ONNX off** (`-no-embed -no-ocr`) | **4,176 / 5,000** files indexed in 60.3 s drain window (~69 files/sec), Peak RAM: **91.7 MB**, Avg CPU: **4.0%**, Crashes: **0** |

### 3. Integrity, Regressions & Crash Recovery

- **Indexing integrity:** **0** unauthorized file modifications or deletions in before/after BLAKE3 snapshots.
- **>260-character paths:** **2 / 2** indexed cleanly.
- **Textless images:** **0** entered `vec_files`.
- **Auto-rename regressions:** **0** renamed when OFF, **0** in unselected roots, **0** inside `fake-project/`, **0** inside `plain-code-app/`.
- **Forced-kill recovery:** Killing the process mid-batch during a 25-file rename left SQLite intact with **0** lost files, **0** disk–DB path mismatches, and full rollback to original filenames.
- **Cleanup / NTFS Junction safety:** Unit test confirmed sandbox cleanup unlinks junctions without touching external target directories.

---

## Installation & Usage

### Windows Installer (Recommended)
Download the latest installer from the GitHub **Releases** page:
- `Semantic.File.OS_0.4.1_x64-setup.exe` (NSIS)
- `Semantic.File.OS_0.4.1_x64_en-US.msi` (MSI)

On first launch, `multilingual-e5-small` (~115 MB) and PP-OCRv4/v5 (~10 MB) are downloaded automatically to `%APPDATA%\SemanticFileOS\models` with a live progress bar.

### Build from Source (Windows / PowerShell)

Prerequisites: **Go 1.23+**, **Node.js 20+**, **Rust (Cargo)** — no C compiler, MinGW, or Python required.

```powershell
# 1. Build Go core, CLI, and Tauri sidecar + onnxruntime.dll bundle
powershell -ExecutionPolicy Bypass -File .\scripts\build-sidecar.ps1

# 2. Install frontend dependencies and build Windows installers
cd app
npm.cmd install
npx.cmd tauri build
```

### CLI & Chaos Test Suite

```powershell
cd core

# Index a folder and run hybrid search
.\bin\sfos-cli.exe index -v "C:\Documents"
.\bin\sfos-cli.exe search -mode hybrid "lease deposit clause"
.\bin\sfos-cli.exe collections -files
.\bin\sfos-cli.exe duplicates

# Run isolated chaos, integrity, and load test in system temp dir
go build -o bin\sfos-chaos-gen.exe ./cmd/sfos-chaos-gen
.\bin\sfos-chaos-gen.exe --small --seed 42 --load-duration 10s
# Include ONNX hybrid search evaluation:
.\bin\sfos-chaos-gen.exe --small --with-onnx --seed 42 --load-duration 10s
```

---

## License

This project is built for local/personal use and development.
