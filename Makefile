# Not the checkout's directory name: .gitignore covers /mark, and the
# Dockerfile copies the binary from there whatever the directory is called.
NAME = mark

# The tag HEAD is exactly at. Anywhere else the version is left unset, so that
# Go's pseudo-version names the commit rather than an older tag.
VERSION = $(shell git describe --tags --exact-match 2>/dev/null)
# "+dirty" when the tree has changes, untracked files too, as go build reports it.
DIRTY = $(if $(shell git status --porcelain 2>/dev/null),+dirty)
COMMIT = $(shell git rev-parse HEAD 2>/dev/null)$(DIRTY)

# The major version in the module path, which a release tag must carry: Go
# will not serve v18.0.0 of a module whose path ends in /v17.
MAJOR = $(shell sed -n 's|^module .*/v||p' go.mod)

.PHONY: build test release clean

build:
	@echo :: building go binary $(or $(VERSION),$(COMMIT))
	CGO_ENABLED=0 go build -trimpath \
		-ldflags "$(if $(VERSION),-X main.version=$(VERSION)) $(if $(COMMIT),-X main.commit=$(COMMIT))" \
		-o $(NAME) \
		./cmd/mark

test:
	go test -race -coverprofile=profile.cov ./... -v

# Tags the tip of the remote's master and pushes that one tag, from which CI
# builds the images and GoReleaser the release:
#
#	make release RELEASE=vX.Y.Z GIT_REMOTE=upstream
#
# GIT_REMOTE is origin unless given. RELEASE counts only on the command line,
# so that a stray one in the environment releases nothing. The shell reads both
# from the environment, where make puts them, so that a quote in one is text.
#
# The remote is asked for the tag first, since pushing one it already has at
# the same commit succeeds and releases nothing. A failed push takes the new
# tag back off, so that the same command can be run again.
release: export GIT_REMOTE ?= origin
release:
	$(if $(and $(filter command line,$(origin RELEASE)),$(RELEASE)),,$(error name the new tag on the command line: make release RELEASE=vX.Y.Z))
	$(if $(GIT_REMOTE),,$(error GIT_REMOTE is empty; name the remote the tag goes to))
	@printf '%s\n' "$$RELEASE" | grep -Eqx 'v$(MAJOR)(\.(0|[1-9][0-9]*)){2}(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?' || { \
		echo "make release: RELEASE=$$RELEASE is not v$(MAJOR).Y.Z or a pre-release such as v$(MAJOR).Y.Z-rc.1" >&2; exit 1; }
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "make release: the tree has changes or untracked files" >&2; exit 1; fi
	@git fetch --quiet --no-tags -- "$$GIT_REMOTE" refs/heads/master
	@if [ "$$(git rev-parse HEAD)" != "$$(git rev-parse FETCH_HEAD)" ]; then \
		echo "make release: HEAD is not the tip of master on $$GIT_REMOTE" >&2; exit 1; fi
	@if git ls-remote --exit-code --tags -- "$$GIT_REMOTE" "refs/tags/$$RELEASE" >/dev/null; then \
		echo "make release: $$GIT_REMOTE already has the tag $$RELEASE" >&2; exit 1; fi
	git tag "$$RELEASE"
	git push -- "$$GIT_REMOTE" "refs/tags/$$RELEASE" || { git tag -d "$$RELEASE"; exit 1; }

clean:
	rm -rf $(NAME)
