package main

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const issTLE = `ISS (ZARYA)
1 25544U 98067A   20349.28181795  .00001103  00000-0  27992-4 0  9997
2 25544  51.6443 177.3570 0001731 128.2351  43.6939 15.49184106259930`

const noNameTLE = `1 43013U 17073A   20349.42821161  .00000132  00000-0  00000+0 0  9994
2 43013  97.4351  62.1413 0011521 280.8454  79.1485 15.24006548171127`

func TestReadTLEs(t *testing.T) {
	objects, err := readTLEs(strings.NewReader(issTLE + "\n" + noNameTLE + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 2 {
		t.Fatalf("got %d objects, want 2", len(objects))
	}
	if objects[0].name != "ISS (ZARYA)" {
		t.Fatalf("got name %q", objects[0].name)
	}
	if objects[0].norad != 25544 {
		t.Fatalf("got NORAD %d, want 25544", objects[0].norad)
	}
	if objects[1].name != "NORAD 43013" {
		t.Fatalf("got fallback name %q", objects[1].name)
	}
	if diff := math.Abs(objects[0].elements.meanMotionRevDay - 15.49184106); diff > 0.00000001 {
		t.Fatalf("mean motion diff = %g", diff)
	}
	if diff := math.Abs(objects[0].elements.eccentricity - 0.0001731); diff > 0.0000001 {
		t.Fatalf("eccentricity diff = %g", diff)
	}
}

func TestSampleTimesIncludesEndWhenAligned(t *testing.T) {
	start := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)
	times := sampleTimes(start, 2*time.Second, time.Second)
	if len(times) != 3 {
		t.Fatalf("got %d times, want 3", len(times))
	}
	if !times[2].Equal(start.Add(2 * time.Second)) {
		t.Fatalf("last time = %s", times[2])
	}
}

func TestRunCommandReportsClosestApproach(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tle")
	if err := os.WriteFile(path, []byte(issTLE+"\n"+noNameTLE+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	err := runCommand([]string{
		"-tle", path,
		"-duration", "2s",
		"-step", "1s",
		"-top", "1",
		"-target", "25544",
		"-start", "2020-12-14T00:00:00Z",
		"-seed", "1",
	}, &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"Sampled orbit: ISS (ZARYA)",
		"Closest approaches: 1",
		"NORAD 43013",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestRunCommandWithClimbReportsFinalOrbit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tle")
	if err := os.WriteFile(path, []byte(issTLE+"\n"+noNameTLE+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	err := runCommand([]string{
		"-tle", path,
		"-duration", "2s",
		"-step", "1s",
		"-top", "1",
		"-target", "25544",
		"-start", "2020-12-14T00:00:00Z",
		"-seed", "1",
		"--climb", "2",
	}, &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"Initial orbit: ISS (ZARYA)",
		"Final orbit: ISS (ZARYA)",
		"Climb steps: 2",
		"Initial top-10 average km:",
		"Final orbit elements:",
		"Closest approaches: 1",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}
