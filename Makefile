BIN_DIR := $(CURDIR)/.bin
HBOT_BIN := $(BIN_DIR)/hbot
INSTALL_DIR ?= $(HOME)/.local/bin
INSTALL_BIN := $(INSTALL_DIR)/hbot
MODULES := contract botcore secret telegram notes workboard clock hbot

.PHONY: all build build-hbot build-contract build-botcore build-secret build-telegram build-notes build-workboard build-clock \
	test test-contract test-botcore test-secret test-telegram test-notes test-workboard test-clock test-hbot \
	lint lint-contract lint-botcore lint-secret lint-telegram lint-notes lint-workboard lint-clock lint-hbot \
	check sync install uninstall clean

all: build

build: build-contract build-botcore build-secret build-telegram build-notes build-workboard build-clock build-hbot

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

build-notes:
	cd notes && go build ./...

build-workboard:
	cd workboard && go build ./...

build-clock:
	cd clock && go build ./...

test: test-contract test-botcore test-secret test-telegram test-notes test-workboard test-clock test-hbot

test-contract:
	cd contract && go test -race ./...

test-botcore:
	cd botcore && go test -race ./...

test-secret:
	cd secret && go test -race ./...

test-telegram:
	cd telegram && go test -race ./...

test-notes:
	cd notes && go test -race ./...

test-workboard:
	cd workboard && go test -race ./...

test-clock:
	cd clock && go test -race ./...

test-hbot:
	cd hbot && go test -race ./...

lint: lint-contract lint-botcore lint-secret lint-telegram lint-notes lint-workboard lint-clock lint-hbot

lint-contract:
	cd contract && golangci-lint run

lint-botcore:
	cd botcore && golangci-lint run

lint-secret:
	cd secret && golangci-lint run

lint-telegram:
	cd telegram && golangci-lint run

lint-notes:
	cd notes && golangci-lint run

lint-workboard:
	cd workboard && golangci-lint run

lint-clock:
	cd clock && golangci-lint run

lint-hbot:
	cd hbot && golangci-lint run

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
