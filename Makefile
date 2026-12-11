# Build, sign, and install the spacekit binaries.
#
# Accessibility and Screen Recording grants are bound to a binary's code
# signature. An ad-hoc signature changes with every build, which orphans the
# grant; signing with a stable self-signed identity keys the grant on the
# identifier and certificate instead, so it survives rebuilds. The identity's
# key lives in the login keychain and asks for the keychain password at every
# use (docs/signing.md). CODESIGN_IDENTITY=- signs ad-hoc.
#
# Each binary is rebuilt every time but replaced in build/ only when its bytes
# change, so an unchanged binary is neither signed nor installed again.
# -buildvcs=false keeps the commit out of the binary, which would otherwise
# change it at every commit.

CODESIGN_IDENTITY ?= spacekit
PREFIX ?= $(HOME)/bin
BINS := spaceswitch spacekeeper
AGENT := bz.ceh.spacekeeper
DAEMON_spaceswitch := bz.ceh.spaceswitch
DAEMON_spacekeeper := $(AGENT)

.PHONY: all build install test clean agent-install agent-uninstall FORCE

all: install

build: $(addprefix build/,$(BINS))

build/%: FORCE
	@mkdir -p build
	go build -buildvcs=false -o $@.new ./cmd/$*
	@if cmp -s $@.new $@; then rm $@.new; else mv $@.new $@; echo "$* changed"; fi

# Signed in place under a temporary name, then renamed over the installed
# binary: overwriting a signed binary in place can leave macOS killing it at
# launch.
$(PREFIX)/%: build/%
	@mkdir -p $(PREFIX)
	cp $< $@.new
	codesign --force --identifier bz.ceh.$* --sign "$(CODESIGN_IDENTITY)" $@.new
	mv $@.new $@
	@launchctl kickstart -k gui/$$(id -u)/$(DAEMON_$*) 2>/dev/null && echo "restarted $(DAEMON_$*)" || true

install: $(addprefix $(PREFIX)/,$(BINS))
	@echo "installed to $(PREFIX)"

test:
	go test ./...

# The spacekeeper agent (`spacekeeper watch`): keeps the arrangement and restores
# windows back. Replaces the earlier separate save and restore agents, which
# it unloads.
LEGACY_AGENTS := bz.ceh.spacekeeper-save bz.ceh.spacekeeper-restore
agent-install:
	for a in $(LEGACY_AGENTS); do launchctl bootout gui/$$(id -u)/$$a 2>/dev/null; rm -f $(HOME)/Library/LaunchAgents/$$a.plist; done; true
	cp dist/$(AGENT).plist $(HOME)/Library/LaunchAgents/$(AGENT).plist
	launchctl bootout gui/$$(id -u)/$(AGENT) 2>/dev/null || true
	@# bootout returns before launchd has removed the job; bootstrapping before then fails with error 5.
	@while launchctl print gui/$$(id -u)/$(AGENT) >/dev/null 2>&1; do sleep 0.2; done
	launchctl bootstrap gui/$$(id -u) $(HOME)/Library/LaunchAgents/$(AGENT).plist
	@echo "spacekeeper agent enabled (log: ~/Library/Logs/spacekeeper/watch.log)"

agent-uninstall:
	launchctl bootout gui/$$(id -u)/$(AGENT) 2>/dev/null || true
	rm -f $(HOME)/Library/LaunchAgents/$(AGENT).plist
	@echo "spacekeeper agent disabled"

clean:
	rm -rf build $(BINS)
