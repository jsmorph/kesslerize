package main

import (
	"bytes"
	"context"
	"io"
	"math"
	"math/rand"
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

type cancelOnRenderWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnRenderWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.Contains(string(p), "Kesslerize TUI") {
		w.cancel()
	}
	return n, err
}

func (w *cancelOnRenderWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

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

func TestRandomCatalogLEOElementsStayInReasonableRange(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	anchor := catalogLEOAnchor{
		perigeeAltitudeKM: 550,
		apogeeAltitudeKM:  560,
		inclinationDeg:    53,
	}
	for i := 0; i < 1000; i++ {
		elements := randomCatalogLEOElements(anchor, rng)
		perigeeAltitudeKM, apogeeAltitudeKM := orbitAltitudeRangeKM(elements)

		if perigeeAltitudeKM < syntheticLEOMinAltitudeKM || perigeeAltitudeKM > syntheticLEOMaxAltitudeKM {
			t.Fatalf("perigee altitude = %f", perigeeAltitudeKM)
		}
		if apogeeAltitudeKM < perigeeAltitudeKM || apogeeAltitudeKM > syntheticLEOMaxAltitudeKM {
			t.Fatalf("apogee altitude = %f, perigee = %f", apogeeAltitudeKM, perigeeAltitudeKM)
		}
		if elements.eccentricity <= 0 || elements.eccentricity > syntheticLEOMaxEccentricity+0.00000001 {
			t.Fatalf("eccentricity = %f", elements.eccentricity)
		}
		if elements.inclinationDeg <= 0 || elements.inclinationDeg >= 180 {
			t.Fatalf("inclination = %f", elements.inclinationDeg)
		}
		if elements.meanMotionRevDay < 13 || elements.meanMotionRevDay > 16 {
			t.Fatalf("mean motion = %f", elements.meanMotionRevDay)
		}
	}
}

func TestBuildCatalogLEOSamplerUsesCatalogAnchors(t *testing.T) {
	objects, err := readTLEs(strings.NewReader(issTLE + "\n" + issCopyTLE + "\n"))
	if err != nil {
		t.Fatal(err)
	}

	sampler, err := buildCatalogLEOSampler(objects)
	if err != nil {
		t.Fatal(err)
	}
	if len(sampler.anchors) != 2 {
		t.Fatalf("got %d anchors, want 2", len(sampler.anchors))
	}

	anchor, err := sampler.selectAnchor(25544, rand.New(rand.NewSource(1)))
	if err != nil {
		t.Fatal(err)
	}
	if objects[anchor.objectIndex].norad != 25544 {
		t.Fatalf("selected NORAD %d, want 25544", objects[anchor.objectIndex].norad)
	}
}

func TestPerturbOrbitElementsUsesAltitudeSurface(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	elements := orbitElementsFromAltitudeRange(550, 560, 53, 10, 20, 30)
	for i := 0; i < 1000; i++ {
		perturbed := perturbOrbitElements(elements, rng)
		perigeeAltitudeKM, apogeeAltitudeKM := orbitAltitudeRangeKM(perturbed)
		if perigeeAltitudeKM < syntheticLEOMinAltitudeKM || apogeeAltitudeKM > syntheticLEOMaxAltitudeKM {
			t.Fatalf("altitude range = %f, %f", perigeeAltitudeKM, apogeeAltitudeKM)
		}
		if apogeeAltitudeKM < perigeeAltitudeKM {
			t.Fatalf("apogee altitude = %f, perigee = %f", apogeeAltitudeKM, perigeeAltitudeKM)
		}
		if perturbed.eccentricity <= 0 || perturbed.eccentricity > syntheticLEOMaxEccentricity+0.00000001 {
			t.Fatalf("eccentricity = %f", perturbed.eccentricity)
		}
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
		"Close approach threshold km: 1000.000",
		"Closest approaches within threshold: 1",
		"ISS COPY",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestRunCommandWithRandomLEOReportsGeneratedElements(t *testing.T) {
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
		"-random-leo",
		"-start", "2020-12-14T00:00:00Z",
		"-seed", "1",
	}, &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"Generated orbit: Random LEO orbit from",
		"NORAD: synthetic",
		"Orbit elements:",
		"Perigee altitude km:",
		"Apogee altitude km:",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestAppendMetricHistoryKeepsLastTenSamples(t *testing.T) {
	var history []tuiMetricSample
	for i := 1; i <= 12; i++ {
		history = appendMetricHistory(history, tuiMetricSample{
			iteration: i,
			scoreKM:   float64(i),
		})
	}

	if len(history) != tuiMetricHistoryLimit {
		t.Fatalf("history length = %d, want %d", len(history), tuiMetricHistoryLimit)
	}
	if history[0].iteration != 3 {
		t.Fatalf("first iteration = %d, want 3", history[0].iteration)
	}
	if history[len(history)-1].iteration != 12 {
		t.Fatalf("last iteration = %d, want 12", history[len(history)-1].iteration)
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
		"--s2-index", "6",
	}, &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"S2 index level: 6",
		"Initial filled top-2 average km: 500.000",
		"Final filled top-2 average km: 500.000",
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
		"--s2-index", "6",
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
		iteration:     2,
		bestIteration: 1,
		promoted:      false,
		current:       evaluation,
		best:          evaluation,
		metricHistory: []tuiMetricSample{
			{iteration: 1, scoreKM: 100},
			{iteration: 2, scoreKM: 25},
		},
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
		"Last 10 metric values",
		"100.000 km",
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
		"Last 10 metric values",
		"ISS",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestRunTUIPrintsBestElementsOnInterrupt(t *testing.T) {
	objects, err := readTLEs(strings.NewReader(issTLE + "\n" + issCopyTLE + "\n"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stdout := &cancelOnRenderWriter{cancel: cancel}
	err = runTUI(ctx, stdout, objects, sampleTimes(time.Date(2020, 12, 14, 0, 0, 0, 0, time.UTC), 2*time.Second, time.Second), nil, runOptions{
		duration:        2 * time.Second,
		step:            time.Second,
		top:             1,
		closeApproachKM: 100,
		seed:            1,
		climbSteps:      0,
		s2IndexLevel:    disabledS2Index,
		start:           time.Date(2020, 12, 14, 0, 0, 0, 0, time.UTC),
		tui:             true,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	output := stdout.String()
	for _, want := range []string{
		"Best orbit on interrupt:",
		"Best orbit elements:",
		"Inclination deg:",
		"Mean motion rev/day:",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}
