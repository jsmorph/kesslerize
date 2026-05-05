package main

import (
	"bytes"
	"context"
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

const issCopyTLE = `ISS COPY
1 25544U 98067A   20349.28181795  .00001103  00000-0  27992-4 0  9997
2 25544  51.6443 177.3570 0001731 128.2351  43.6939 15.49184106259930`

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

func TestParseDistanceKM(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  float64
	}{
		{input: "100km", want: 100},
		{input: "100 km", want: 100},
		{input: "12.5", want: 12.5},
	} {
		got, err := parseDistanceKM(tc.input)
		if err != nil {
			t.Fatalf("parseDistanceKM(%q): %v", tc.input, err)
		}
		if got != tc.want {
			t.Fatalf("parseDistanceKM(%q) = %f, want %f", tc.input, got, tc.want)
		}
	}
}

func TestFilledAverageClosestDistanceUsesThresholdForMissingSlots(t *testing.T) {
	score, err := filledAverageClosestDistance([]closestApproach{{distanceKM: 25}}, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if score != 92.5 {
		t.Fatalf("score = %f, want 92.5", score)
	}

	score, err = filledAverageClosestDistance(nil, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if score != 100 {
		t.Fatalf("empty score = %f, want 100", score)
	}
}

func TestRunCommandReportsClosestApproach(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tle")
	if err := os.WriteFile(path, []byte(issTLE+"\n"+issCopyTLE+"\n"), 0o600); err != nil {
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
		"Tracked objects: 2",
		"Close approach threshold km: 100.000",
		"Closest approaches within threshold: 1",
		"ISS COPY",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestRunCommandWithClimbReportsFinalOrbit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tle")
	if err := os.WriteFile(path, []byte(issTLE+"\n"+issCopyTLE+"\n"), 0o600); err != nil {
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
		"Initial filled top-1 average km:",
		"Final orbit elements:",
		"Closest approaches within threshold: 1",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestRunCommandWithS2IndexReportsIndexedObjective(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tle")
	if err := os.WriteFile(path, []byte(issTLE+"\n"+issCopyTLE+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	err := runCommand([]string{
		"-tle", path,
		"-duration", "2s",
		"-step", "1s",
		"-top", "2",
		"-target", "25544",
		"-start", "2020-12-14T00:00:00Z",
		"-seed", "1",
		"--climb", "2",
		"--s2-index", "7",
	}, &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"S2 index level: 7",
		"Initial filled top-2 average km: 50.000",
		"Final filled top-2 average km: 50.000",
		"Closest approaches within threshold: 1",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
	for _, reject := range []string{
		"exact close-approach average",
		"indexed close-approach average",
		"close-approach average",
		"close-approach sum",
	} {
		if strings.Contains(output, reject) {
			t.Fatalf("output contains %q:\n%s", reject, output)
		}
	}
}

func TestS2IndexRequiresClimb(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tle")
	if err := os.WriteFile(path, []byte(issTLE+"\n"+issCopyTLE+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := runCommand([]string{
		"-tle", path,
		"--s2-index", "7",
	}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "-s2-index requires -climb") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRenderTUIShowsBestCloseApproaches(t *testing.T) {
	objects, err := readTLEs(strings.NewReader(issTLE + "\n" + issCopyTLE + "\n"))
	if err != nil {
		t.Fatal(err)
	}

	evaluation := orbitEvaluation{
		orbit: objects[0],
		approaches: []closestApproach{
			{
				object:     objects[1],
				distanceKM: 25,
				at:         time.Date(2020, 12, 14, 0, 0, 0, 0, time.UTC),
			},
		},
		scoreKM: 25,
	}
	var stdout bytes.Buffer
	err = renderTUI(&stdout, tuiState{
		iteration:       2,
		bestIteration:   1,
		promoted:        false,
		current:         evaluation,
		best:            evaluation,
		catalogCount:    2,
		closeApproachKM: 100,
		top:             1,
		start:           time.Date(2020, 12, 14, 0, 0, 0, 0, time.UTC),
		duration:        2 * time.Second,
		step:            time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"Kesslerize TUI",
		"Best filled top-1 average km: 25.000",
		"Top 1 close approaches",
		"ISS COPY",
		"Press Ctrl-C to stop.",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
	if !strings.Contains(output, "#") {
		t.Fatalf("output missing bar:\n%s", output)
	}
}

func TestRunTUIRunsBoundedIterations(t *testing.T) {
	objects, err := readTLEs(strings.NewReader(issTLE + "\n" + issCopyTLE + "\n"))
	if err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	err = runTUI(context.Background(), &stdout, objects, sampleTimes(time.Date(2020, 12, 14, 0, 0, 0, 0, time.UTC), 2*time.Second, time.Second), nil, runOptions{
		duration:        2 * time.Second,
		step:            time.Second,
		top:             1,
		closeApproachKM: 100,
		seed:            1,
		climbSteps:      0,
		s2IndexLevel:    disabledS2Index,
		start:           time.Date(2020, 12, 14, 0, 0, 0, 0, time.UTC),
		tui:             true,
	}, 2)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"Kesslerize TUI",
		"Iteration: 2",
		"Top 1 close approaches",
		"ISS",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}
