SHELL := /usr/bin/env bash
.DEFAULT_GOAL := help

REMOTE ?= public
REPO ?= phyrevue/SuoX
WORKTREE_DIR ?= .worktrees/public
INSTALL_BIN ?= $(HOME)/.local/bin/suox

.PHONY: help version-get version-check version-set privacy-check check test build \
	release-package release-draft release-draft-dry worktree-public install-local

help: ## Show available workflow targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'

version-get: ## Print current SuoX version from wails.json
	@./scripts/version.sh get

version-check: ## Verify version consistency across wails.json, frontend, and README
	@./scripts/version.sh check

version-set: ## Bump version across all files (usage: make version-set VERSION=0.1.5)
	@test -n "$(VERSION)" || (echo "Usage: make version-set VERSION=X.Y.Z" >&2; exit 1)
	@./scripts/version.sh set "$(VERSION)"

privacy-check: ## Run version check and scan for private paths/secrets/sensitive files
	@./scripts/prepublish-check.sh --privacy-only

check: ## Run full pre-publish verification (version, privacy, frontend build/test, Go test)
	@./scripts/prepublish-check.sh

test: ## Run frontend and Go tests
	@npm --prefix frontend run build
	@npm --prefix frontend test
	@go test -tags webkit2_41 ./...

build: ## Build local production binary to build/bin/suox
	@npm --prefix frontend run build
	@go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .

release-package: ## Build & verify Linux release tarball + SHA256SUMS from a clean worktree
	@./scripts/package-release.sh

release-draft-dry: ## Dry-run pushing tag and creating a GitHub Release draft
	@./scripts/release-publish.sh --dry-run --remote "$(REMOTE)" --repo "$(REPO)"

release-draft: ## Push main + tag vX.Y.Z and create a GitHub Release draft via gh
	@./scripts/release-publish.sh --remote "$(REMOTE)" --repo "$(REPO)" $(if $(NOTES),--notes-file "$(NOTES)",)

worktree-public: ## Create or update a clean detached checkout of public/main at $(WORKTREE_DIR)
	@git fetch "$(REMOTE)" --tags
	@if [ -d "$(WORKTREE_DIR)" ]; then \
		git -C "$(WORKTREE_DIR)" checkout --detach "$(REMOTE)/main"; \
	else \
		mkdir -p "$(dir $(WORKTREE_DIR))"; \
		git worktree add --detach "$(WORKTREE_DIR)" "$(REMOTE)/main"; \
	fi
	@echo "Clean public checkout ready at $(WORKTREE_DIR)"

install-local: build ## Install locally built binary to $(INSTALL_BIN) (atomic replace)
	@mkdir -p "$(dir $(INSTALL_BIN))"
	@install -m 0755 build/bin/suox "$(INSTALL_BIN).tmp"
	@mv -f "$(INSTALL_BIN).tmp" "$(INSTALL_BIN)"
	@echo "Installed $(INSTALL_BIN)"
