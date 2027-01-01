BIN_DIR := $(CURDIR)/.bin
HBOT_BIN := $(BIN_DIR)/hbot
INSTALL_DIR ?= $(HOME)/.local/bin
INSTALL_BIN := $(INSTALL_DIR)/hbot
MODULES := contract botcore secret telegram irc hbot
GO_ARCH_LINT_VERSION := v1.19.3
GO_ARCH_LINT_BIN := $(BIN_DIR)/go-arch-lint-$(GO_ARCH_LINT_VERSION)
ARCH_LINT_MODULES := botcore secret telegram irc hbot

.PHONY: all build build-hbot build-contract build-botcore build-secret build-telegram build-irc \
	test test-contract test-botcore test-secret test-telegram test-irc test-hbot \
	lint lint-arch lint-contract lint-botcore lint-secret lint-telegram lint-irc lint-hbot \
	check sync install uninstall clean

all: build

build: build-contract build-botcore build-secret build-telegram build-irc build-hbot

build-hbot:
	@mkdir -p "$(BIN_DIR)"
	cd hbot && go build -o "$(HBOT_BIN)" ./cmd/hbot

build-contract:
	cd contract && go build ./...

build-botcore:
	cd botcore && go build ./...

build-secret:
	cd secret && go build ./...

build-telegram:
	cd telegram && go build ./...

build-irc:
	cd irc && go build ./...

test: test-contract test-botcore test-secret test-telegram test-irc test-hbot

test-contract:
	cd contract && go test -race ./...

test-botcore:
	cd botcore && go test -race ./...

test-secret:
	cd secret && go test -race ./...

test-telegram:
	cd telegram && go test -race ./...

test-irc:
	cd irc && go test -race ./...

test-hbot:
	cd hbot && go test -race ./...

$(GO_ARCH_LINT_BIN):
	@mkdir -p "$(BIN_DIR)"
	@tmp="$$(mktemp -d)"; \
	trap 'rm -rf "$$tmp"' EXIT; \
	GOWORK=off GOBIN="$$tmp" go install "github.com/fe3dback/go-arch-lint@$(GO_ARCH_LINT_VERSION)" && \
	mv -f "$$tmp/go-arch-lint" "$(GO_ARCH_LINT_BIN)"

lint: lint-contract lint-botcore lint-secret lint-telegram lint-irc lint-hbot

lint-arch: $(GO_ARCH_LINT_BIN)
	@for mod in $(ARCH_LINT_MODULES); do \
		echo "==> go-arch-lint ($$mod)"; \
		(cd "$$mod" && "$(GO_ARCH_LINT_BIN)" check) || exit 1; \
	done

lint-contract:
	cd contract && golangci-lint run

lint-botcore: $(GO_ARCH_LINT_BIN)
	cd botcore && golangci-lint run && "$(GO_ARCH_LINT_BIN)" check

lint-secret: $(GO_ARCH_LINT_BIN)
	cd secret && golangci-lint run && "$(GO_ARCH_LINT_BIN)" check

lint-telegram: $(GO_ARCH_LINT_BIN)
	cd telegram && golangci-lint run && "$(GO_ARCH_LINT_BIN)" check

lint-irc: $(GO_ARCH_LINT_BIN)
	cd irc && golangci-lint run && "$(GO_ARCH_LINT_BIN)" check

lint-hbot: $(GO_ARCH_LINT_BIN)
	cd hbot && golangci-lint run && "$(GO_ARCH_LINT_BIN)" check

check: lint test build

sync:
	go work sync
	go mod download

install: build-hbot
	@mkdir -p "$(INSTALL_DIR)"
	@tmp="$(INSTALL_BIN).tmp.$$$$"; \
	install -m 0755 "$(HBOT_BIN)" "$$tmp" && mv -f "$$tmp" "$(INSTALL_BIN)"
	@echo "Installed hbot to $(INSTALL_BIN)"

uninstall:
	rm -f "$(INSTALL_BIN)"

clean:
	rm -rf "$(BIN_DIR)" hbot/bin
