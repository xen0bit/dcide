CURRENT_REVISION := $(shell git rev-parse --short HEAD 2>/dev/null)
VERSION          := $(shell git describe --tags --always --dirty 2>/dev/null || echo devel)
LDFLAGS          := -s -w -X main.version=$(VERSION) -X main.commit=$(CURRENT_REVISION)

.PHONY: all
all: build

.PHONY: build
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o dcide ./cmd/dcide

# build-nogui leaves `dcide gui` (and Tcl/Tk, about 22 MB) out.
.PHONY: build-nogui
build-nogui:
	CGO_ENABLED=0 go build -trimpath -tags nogui -ldflags="$(LDFLAGS)" -o dcide ./cmd/dcide

# smoke-gui asks a question in the window and checks the answer arrives;
# it needs a display and the model (under xvfb-run on a server).
.PHONY: smoke-gui
smoke-gui: build
	./dcide gui --smoke

.PHONY: install
install:
	CGO_ENABLED=0 go install -trimpath -ldflags="$(LDFLAGS)" ./cmd/dcide

# The web page `dcide serve --http` serves at /ui/: sources in
# internal/web/src, built with bun (https://bun.sh) into internal/web/dist,
# and embedded by -tags embed_web. build and install leave it out (the page
# then says how to get it); build-web and install-web put it in, as
# releases do. While working on it, DCIDE_WEB_DIR=internal/web/dist serves
# the built page without rebuilding dcide.
WEB_SRC := internal/web/src

.PHONY: web.build
web.build:
	cd $(WEB_SRC) && bun run build

.PHONY: web.test
web.test:
	cd $(WEB_SRC) && bun test

.PHONY: build-web
build-web: web.build
	CGO_ENABLED=0 go build -trimpath -tags embed_web -ldflags="$(LDFLAGS)" -o dcide ./cmd/dcide

.PHONY: install-web
install-web: web.build
	CGO_ENABLED=0 go install -trimpath -tags embed_web -ldflags="$(LDFLAGS)" ./cmd/dcide

# test-web tests the page's code, builds it, and checks the build that
# dcide embeds.
.PHONY: test-web
test-web: web.test web.build
	DCIDE_OFFLINE=1 go test -tags embed_web ./internal/web/... ./internal/webui/...

# Tests never download the model: DCIDE_OFFLINE makes one that tries fail.
# The model's own tests run when DCIDE_TEST_D1_DIR and DCIDE_TEST_ORT_LIB
# name a copy (see test-model).
.PHONY: test
test:
	DCIDE_OFFLINE=1 go test -race -timeout 30m ./...

.PHONY: test-short
test-short:
	DCIDE_OFFLINE=1 go test -short ./...

# test-model runs the model-gated tests against dcide's (or pwrq's) cache:
# d1-2B's, and the speech model's when `dcide fetch --audio` has fetched it.
# `dcide fetch` first if neither cache has d1-2B.
.PHONY: test-model
test-model:
	@ucache=$$(dirname "$$(go env GOCACHE)"); \
	for cache in "$$DCIDE_CACHE_DIR" "$$ucache/dcide/d1" "$$ucache/pwrq/d1"; do \
		dir=$$(ls -d "$$cache"/models/LiquidAI__d1-2B-ONNX/* 2>/dev/null | head -1); \
		lib=$$(ls "$$cache"/runtime/*-cpu/*onnxruntime*.so* "$$cache"/runtime/*-cpu/*onnxruntime*.dylib "$$cache"/runtime/*-cpu/onnxruntime.dll 2>/dev/null | grep -v _providers_ | sort -V | tail -1); \
		if [ -n "$$dir" ] && [ -n "$$lib" ]; then break; fi; \
	done; \
	test -n "$$dir" -a -n "$$lib" || { echo "no cached model: run dcide fetch"; exit 1; }; \
	asr=$$(ls -d "$$DCIDE_CACHE_DIR"/models/onnx-community__cohere-transcribe-2.0-ONNX/* "$$ucache"/dcide/d1/models/onnx-community__cohere-transcribe-2.0-ONNX/* 2>/dev/null | head -1); \
	omni=$$(ls -d "$$DCIDE_CACHE_DIR"/models/LiquidAI__d1-Omni-2B-ONNX/* "$$ucache"/dcide/d1/models/LiquidAI__d1-Omni-2B-ONNX/* 2>/dev/null | head -1); \
	echo "model $$dir"; echo "runtime $$lib"; echo "speech model $${asr:-none (dcide fetch --audio)}"; \
	echo "d1-omni-2B $${omni:-none (dcide fetch --model d1-omni-2B)}"; \
	DCIDE_TEST_D1_DIR=$$dir DCIDE_TEST_ASR_DIR=$$asr DCIDE_TEST_OMNI_DIR=$$omni DCIDE_TEST_ORT_LIB=$$lib go test -timeout 30m ./...

# bench times the typical workflows end to end with the real model (asks
# about text, a photo and videos, the example flows' test sets, batches),
# and says which stage the time goes to. BENCH_ARGS passes flags, e.g.
# BENCH_ARGS="-json before.json" then BENCH_ARGS="-compare before.json".
.PHONY: bench
bench:
	go run ./internal/tools/bench $(BENCH_ARGS)

.PHONY: test-coverage
test-coverage:
	DCIDE_OFFLINE=1 go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

# mcp.claude and mcp.opencode install dcide, then register it (and its
# agent skill) with Claude Code or opencode.
.PHONY: mcp.claude
mcp.claude: install
	"$$(go env GOBIN | grep . || echo "$$(go env GOPATH)/bin")/dcide" mcp install claude

.PHONY: mcp.opencode
mcp.opencode: install
	"$$(go env GOBIN | grep . || echo "$$(go env GOPATH)/bin")/dcide" mcp install opencode

.PHONY: lint
lint:
	go vet ./...
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run ./...; \
	else echo "golangci-lint not installed; skipped"; fi

.PHONY: fmt
fmt:
	go fmt ./...

# d1.lock re-pins internal/d1/assets/d1.lock.json against Hugging Face and
# PyPI.
.PHONY: d1.lock
d1.lock:
	go run ./internal/tools/d1assets lock

# d1.fixtures regenerates internal/d1/testdata from d1-2B's own Python code. It
# needs that checkpoint, its ONNX export and a Python environment with
# transformers, torch, torchvision and onnxruntime; see the scripts.
.PHONY: d1.fixtures
d1.fixtures:
	@test -n "$(D1_SNAPSHOT)" -a -n "$(D1_ONNX)" -a -n "$(PYTHON)" || \
		(echo "set D1_SNAPSHOT, D1_ONNX and PYTHON" && exit 1)
	$(PYTHON) internal/tools/d1fixtures/tokenizer_fixtures.py $(D1_ONNX)/tokenizer.json internal/d1/testdata/tokenizer_fixtures.json
	$(PYTHON) internal/tools/d1fixtures/parsing_fixtures.py $(D1_SNAPSHOT) internal/d1/testdata/parsing_fixtures.json
	$(PYTHON) internal/tools/d1fixtures/reference.py $(D1_SNAPSHOT) $(D1_ONNX) internal/d1/testdata
	$(PYTHON) internal/tools/d1fixtures/vision_fixtures.py $(D1_SNAPSHOT) internal/d1/testdata

.PHONY: snapshot
snapshot:
	goreleaser release --snapshot --clean --skip=sign,publish,announce

.PHONY: clean
clean:
	rm -f dcide dcide.exe coverage.out coverage.html
	rm -rf dist
	go clean ./...

.PHONY: help
help:
	@echo "make build        - build ./dcide"
	@echo "make install      - go install dcide"
	@echo "make build-web    - build ./dcide with its web page (needs bun)"
	@echo "make install-web  - go install dcide with its web page (needs bun)"
	@echo "make web.build    - build the web page into internal/web/dist"
	@echo "make web.test     - the web page's own tests (bun test)"
	@echo "make test-web     - those, the build, and the embedded page's check"
	@echo "make test         - offline tests (no model download)"
	@echo "make test-model   - also run the tests that need the real model"
	@echo "make bench        - time the typical workflows with the real model"
	@echo "make lint         - go vet and golangci-lint"
	@echo "make mcp.claude   - install, then register dcide (and its skill) with Claude Code"
	@echo "make mcp.opencode - install, then register dcide (and its skill) with opencode"
	@echo "make snapshot     - goreleaser dry run into dist/"
	@echo "make d1.lock      - re-pin the model and runtime downloads"
	@echo "make d1.fixtures  - regenerate internal/d1/testdata from d1-2B's Python code"
