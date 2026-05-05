BIN := bin/kesslerize
TLE ?= starlink.tle
CLIMB ?= 10
S2_INDEX ?= 7
CLOSE_APPROACH ?= 100km
S2_INDEX_FLAG := $(if $(S2_INDEX),-s2-index $(S2_INDEX),)
STARLINK_TLE_URL := https://celestrak.org/NORAD/elements/gp.php?GROUP=starlink&FORMAT=tle

.PHONY: build download run tui

build:
	go build -o $(BIN) .

download:
	mkdir -p $(dir $(TLE))
	curl -fsSL '$(STARLINK_TLE_URL)' -o '$(TLE)'

run: build
	$(BIN) run -tle $(TLE) -duration 1m -step 1s -climb $(CLIMB) -close-approach $(CLOSE_APPROACH) $(S2_INDEX_FLAG)

tui: build
	$(BIN) run -tle $(TLE) -top 30 -duration 5m -step 1s -climb 100 -close-approach $(CLOSE_APPROACH) $(S2_INDEX_FLAG) --tui --random-leo
