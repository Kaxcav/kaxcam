VERSION ?= 0.2.0
BIN     := bin/kaxcam
PNPM    ?= pnpm

.PHONY: web build build-go test e2e run install probe

web:
	@if [ ! -f web/package.json ]; then echo "web: front ainda não existe (web/package.json ausente); pulando"; exit 0; fi
	@command -v $(PNPM) >/dev/null 2>&1 || { echo "web: '$(PNPM)' não encontrado; instale com: npm install -g pnpm"; exit 1; }
	cd web && $(PNPM) install && $(PNPM) build

build: web build-go

build-go:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BIN) ./cmd/kaxcam

test:
	go vet ./... && go test -race ./...

e2e: build
	node web/e2e/run.mjs

run: build
	$(BIN)

install: build
	install -d $(HOME)/.local/bin
	install -m 0755 $(BIN) $(HOME)/.local/bin/kaxcam

probe:
	python3 tools/latency_probe.py
