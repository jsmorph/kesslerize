package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	sgp4go "github.com/morphism/sgp4go"
)

type object struct {
	name     string
	line1    string
	line2    string
	elements orbitElements
	tle      *sgp4go.TLE
	norad    int
}

type closestApproach struct {
	object     object
	distanceKM float64
	at         time.Time
}

type orbitElements struct {
	inclinationDeg   float64
	raanDeg          float64
	eccentricity     float64
	argPerigeeDeg    float64
	meanAnomalyDeg   float64
	meanMotionRevDay float64
}

type orbitEvaluation struct {
	orbit      object
	approaches []closestApproach
	skipped    int
	firstErr   error
	scoreKM    float64
}

type climbSummary struct {
	steps          int
	accepted       int
	initialScoreKM float64
	finalScoreKM   float64
	initialOrbit   object
}

const climbObjectiveCount = 10

func main() {
	if err := runCLI(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("missing subcommand")
	}

	switch args[0] {
	case "run":
		return runCommand(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: kesslerize <subcommand> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Subcommands:")
	fmt.Fprintln(w, "  run    sample one catalog orbit and rank closest approaches")
}

func runCommand(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)

	tlePath := fs.String("tle", "", "path to a TLE file")
	duration := fs.Duration("duration", 2*time.Hour, "propagation duration")
	step := fs.Duration("step", time.Second, "propagation time step")
	top := fs.Int("top", 10, "number of closest approaches to report")
	seed := fs.Int64("seed", time.Now().UnixNano(), "random seed for catalog sampling")
	target := fs.Int("target", 0, "NORAD catalog number to evaluate instead of sampling")
	climbSteps := fs.Int("climb", 0, "hill-climbing steps to run before reporting")
	startText := fs.String("start", "", "UTC start time in RFC3339 format")

	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: kesslerize run -tle FILE [flags]")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tlePath == "" {
		fs.Usage()
		return errors.New("missing -tle")
	}
	if *duration <= 0 {
		return errors.New("-duration must be greater than zero")
	}
	if *step <= 0 {
		return errors.New("-step must be greater than zero")
	}
	if *top <= 0 {
		return errors.New("-top must be greater than zero")
	}
	if *climbSteps < 0 {
		return errors.New("-climb must be greater than or equal to zero")
	}

	start := time.Now().UTC()
	if *startText != "" {
		t, err := time.Parse(time.RFC3339, *startText)
		if err != nil {
			return fmt.Errorf("parse -start: %w", err)
		}
		start = t.UTC()
	}

	objects, err := readTLEFile(*tlePath)
	if err != nil {
		return err
	}
	if len(objects) < 2 {
		return fmt.Errorf("need at least two TLE objects, found %d", len(objects))
	}

	sampled, sampledIndex, err := selectObject(objects, *target, *seed)
	if err != nil {
		return err
	}

	times := sampleTimes(start, *duration, *step)
	evaluation, summary, err := evaluateRun(objects, sampled, sampledIndex, times, *seed, *climbSteps)
	if err != nil {
		return err
	}

	reportCount := min(*top, len(evaluation.approaches))
	return printRunReport(stdout, evaluation, summary, len(objects), start, *duration, *step, *seed, reportCount, evaluation.approaches[:reportCount])
}

func readTLEFile(path string) ([]object, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open TLE file: %w", err)
	}

	objects, err := readTLEs(f)
	closeErr := f.Close()
	if err != nil {
		return nil, fmt.Errorf("read TLE file: %w", err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close TLE file: %w", closeErr)
	}
	return objects, nil
}

func readTLEs(r io.Reader) ([]object, error) {
	scanner := bufio.NewScanner(r)
	var objects []object
	var pendingName string
	var line1 string

	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		switch {
		case strings.HasPrefix(line, "1 "):
			line1 = line
		case strings.HasPrefix(line, "2 "):
			if line1 == "" {
				return nil, fmt.Errorf("line %d: line 2 without line 1", lineNumber)
			}
			tle, err := sgp4go.NewTLE(line1, line)
			if err != nil {
				return nil, fmt.Errorf("line %d: parse TLE: %w", lineNumber, err)
			}
			elements, err := parseOrbitElements(line)
			if err != nil {
				return nil, fmt.Errorf("line %d: parse orbit elements: %w", lineNumber, err)
			}
			name := pendingName
			if name == "" {
				name = fmt.Sprintf("NORAD %d", tle.NoradCatNum())
			}
			objects = append(objects, object{
				name:     name,
				line1:    line1,
				line2:    line,
				elements: elements,
				tle:      tle,
				norad:    tle.NoradCatNum(),
			})
			pendingName = ""
			line1 = ""
		default:
			if line1 != "" {
				return nil, fmt.Errorf("line %d: expected line 2 after line 1", lineNumber)
			}
			pendingName = line
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if line1 != "" {
		return nil, errors.New("unterminated TLE line 1 at end of file")
	}

	return objects, nil
}

func parseOrbitElements(line2 string) (orbitElements, error) {
	if len(line2) < 63 {
		return orbitElements{}, fmt.Errorf("line 2 is too short: got %d bytes", len(line2))
	}

	inclinationDeg, err := parseFixedFloat(line2, 8, 16)
	if err != nil {
		return orbitElements{}, fmt.Errorf("inclination: %w", err)
	}
	raanDeg, err := parseFixedFloat(line2, 17, 25)
	if err != nil {
		return orbitElements{}, fmt.Errorf("right ascension: %w", err)
	}
	eccentricity, err := parseImpliedDecimal(line2, 26, 33)
	if err != nil {
		return orbitElements{}, fmt.Errorf("eccentricity: %w", err)
	}
	argPerigeeDeg, err := parseFixedFloat(line2, 34, 42)
	if err != nil {
		return orbitElements{}, fmt.Errorf("argument of perigee: %w", err)
	}
	meanAnomalyDeg, err := parseFixedFloat(line2, 43, 51)
	if err != nil {
		return orbitElements{}, fmt.Errorf("mean anomaly: %w", err)
	}
	meanMotionRevDay, err := parseFixedFloat(line2, 52, 63)
	if err != nil {
		return orbitElements{}, fmt.Errorf("mean motion: %w", err)
	}

	return orbitElements{
		inclinationDeg:   inclinationDeg,
		raanDeg:          raanDeg,
		eccentricity:     eccentricity,
		argPerigeeDeg:    argPerigeeDeg,
		meanAnomalyDeg:   meanAnomalyDeg,
		meanMotionRevDay: meanMotionRevDay,
	}, nil
}

func parseFixedFloat(s string, start, end int) (float64, error) {
	return strconv.ParseFloat(strings.TrimSpace(s[start:end]), 64)
}

func parseImpliedDecimal(s string, start, end int) (float64, error) {
	return strconv.ParseFloat("0."+strings.TrimSpace(s[start:end]), 64)
}

func selectObject(objects []object, target int, seed int64) (object, int, error) {
	if target > 0 {
		for i, obj := range objects {
			if obj.norad == target {
				return obj, i, nil
			}
		}
		return object{}, 0, fmt.Errorf("target NORAD catalog number %d not found", target)
	}

	rng := rand.New(rand.NewSource(seed))
	index := rng.Intn(len(objects))
	return objects[index], index, nil
}

func evaluateRun(objects []object, sampled object, sampledIndex int, times []time.Time, seed int64, climbSteps int) (orbitEvaluation, *climbSummary, error) {
	initial, err := evaluateOrbit(objects, sampled, sampledIndex, times, climbObjectiveCount)
	if err != nil {
		return orbitEvaluation{}, nil, err
	}
	if climbSteps == 0 {
		return initial, nil, nil
	}

	final, summary, err := climbOrbit(objects, sampledIndex, initial, times, seed, climbSteps)
	if err != nil {
		return orbitEvaluation{}, nil, err
	}
	return final, summary, nil
}

func evaluateOrbit(objects []object, candidate object, skipIndex int, times []time.Time, objectiveCount int) (orbitEvaluation, error) {
	approaches, skipped, firstErr, err := findClosestApproaches(objects, candidate, skipIndex, times)
	if err != nil {
		return orbitEvaluation{}, err
	}
	sort.Slice(approaches, func(i, j int) bool {
		return approaches[i].distanceKM < approaches[j].distanceKM
	})

	score, err := averageClosestDistance(approaches, objectiveCount)
	if err != nil {
		return orbitEvaluation{}, err
	}

	return orbitEvaluation{
		orbit:      candidate,
		approaches: approaches,
		skipped:    skipped,
		firstErr:   firstErr,
		scoreKM:    score,
	}, nil
}

func climbOrbit(objects []object, skipIndex int, initial orbitEvaluation, times []time.Time, seed int64, steps int) (orbitEvaluation, *climbSummary, error) {
	rng := rand.New(rand.NewSource(seed + 1))
	best := initial
	accepted := 0

	for step := 0; step < steps; step++ {
		elements := perturbOrbitElements(best.orbit.elements, rng)
		candidate, err := objectWithElements(best.orbit, elements)
		if err != nil {
			return orbitEvaluation{}, nil, fmt.Errorf("create climb candidate at step %d: %w", step+1, err)
		}

		evaluation, err := evaluateOrbit(objects, candidate, skipIndex, times, climbObjectiveCount)
		if err != nil {
			return orbitEvaluation{}, nil, fmt.Errorf("evaluate climb candidate at step %d: %w", step+1, err)
		}
		if evaluation.scoreKM < best.scoreKM {
			best = evaluation
			accepted++
		}
	}

	return best, &climbSummary{
		steps:          steps,
		accepted:       accepted,
		initialScoreKM: initial.scoreKM,
		finalScoreKM:   best.scoreKM,
		initialOrbit:   initial.orbit,
	}, nil
}

func perturbOrbitElements(elements orbitElements, rng *rand.Rand) orbitElements {
	elements.inclinationDeg = clamp(elements.inclinationDeg+rng.NormFloat64()*0.02, 0.001, 179.999)
	elements.raanDeg = normalizeDegrees(elements.raanDeg + rng.NormFloat64()*0.05)
	elements.eccentricity = clamp(elements.eccentricity+rng.NormFloat64()*0.00001, 0.0000001, 0.25)
	elements.argPerigeeDeg = normalizeDegrees(elements.argPerigeeDeg + rng.NormFloat64()*0.05)
	elements.meanAnomalyDeg = normalizeDegrees(elements.meanAnomalyDeg + rng.NormFloat64()*0.10)
	elements.meanMotionRevDay = clamp(elements.meanMotionRevDay+rng.NormFloat64()*0.0002, 1, 18)
	return elements
}

func objectWithElements(base object, elements orbitElements) (object, error) {
	tle, err := sgp4go.NewTLE(base.line1, base.line2)
	if err != nil {
		return object{}, err
	}

	elements.raanDeg = nonzeroDegrees(elements.raanDeg)
	elements.argPerigeeDeg = nonzeroDegrees(elements.argPerigeeDeg)
	elements.meanAnomalyDeg = nonzeroDegrees(elements.meanAnomalyDeg)
	tle.Set(
		time.Time{},
		0,
		0,
		0,
		elements.inclinationDeg,
		elements.raanDeg,
		elements.eccentricity,
		elements.argPerigeeDeg,
		elements.meanAnomalyDeg,
		elements.meanMotionRevDay,
		0,
	)

	base.tle = tle
	base.elements = elements
	return base, nil
}

func averageClosestDistance(approaches []closestApproach, count int) (float64, error) {
	n := min(count, len(approaches))
	if n == 0 {
		return 0, errors.New("no valid closest approaches to score")
	}

	total := 0.0
	for _, approach := range approaches[:n] {
		total += approach.distanceKM
	}
	return total / float64(n), nil
}

func findClosestApproaches(objects []object, candidate object, skipIndex int, times []time.Time) ([]closestApproach, int, error, error) {
	sampledPositions := make([]sgp4go.Vect, len(times))

	for i, t := range times {
		eph, err := candidate.tle.Prop(t)
		if err != nil {
			return nil, 0, nil, fmt.Errorf("propagate candidate orbit %d at %s: %w", candidate.norad, t.Format(time.RFC3339), err)
		}
		sampledPositions[i] = eph.ECI
	}

	var approaches []closestApproach
	var skipped int
	var firstErr error
	for i, obj := range objects {
		if i == skipIndex {
			continue
		}

		bestDistance := math.Inf(1)
		var bestTime time.Time
		failed := false
		for j, t := range times {
			eph, err := obj.tle.Prop(t)
			if err != nil {
				skipped++
				if firstErr == nil {
					firstErr = fmt.Errorf("propagate object %d at %s: %w", obj.norad, t.Format(time.RFC3339), err)
				}
				failed = true
				break
			}
			d := distanceKM(sampledPositions[j], eph.ECI)
			if d < bestDistance {
				bestDistance = d
				bestTime = t
			}
		}
		if failed {
			continue
		}

		approaches = append(approaches, closestApproach{
			object:     obj,
			distanceKM: bestDistance,
			at:         bestTime,
		})
	}

	return approaches, skipped, firstErr, nil
}

func sampleTimes(start time.Time, duration, step time.Duration) []time.Time {
	count := int(duration/step) + 1
	times := make([]time.Time, 0, count)
	end := start.Add(duration)
	for t := start; !t.After(end); t = t.Add(step) {
		times = append(times, t)
	}
	return times
}

func distanceKM(a, b sgp4go.Vect) float64 {
	x := a.X - b.X
	y := a.Y - b.Y
	z := a.Z - b.Z
	return math.Sqrt(x*x + y*y + z*z)
}

func clamp(value, low, high float64) float64 {
	return min(max(value, low), high)
}

func normalizeDegrees(value float64) float64 {
	value = math.Mod(value, 360)
	if value < 0 {
		value += 360
	}
	return value
}

func nonzeroDegrees(value float64) float64 {
	if value == 0 {
		return 360
	}
	return value
}

func printRunReport(w io.Writer, evaluation orbitEvaluation, summary *climbSummary, catalogCount int, start time.Time, duration, step time.Duration, seed int64, reportCount int, approaches []closestApproach) error {
	var report strings.Builder
	if summary == nil {
		fmt.Fprintf(&report, "Sampled orbit: %s\n", evaluation.orbit.name)
	} else {
		fmt.Fprintf(&report, "Initial orbit: %s\n", summary.initialOrbit.name)
		fmt.Fprintf(&report, "Final orbit: %s\n", evaluation.orbit.name)
	}
	fmt.Fprintf(&report, "NORAD: %d\n", evaluation.orbit.norad)
	fmt.Fprintf(&report, "Catalog objects: %d\n", catalogCount)
	fmt.Fprintf(&report, "Compared objects: %d\n", len(evaluation.approaches))
	fmt.Fprintf(&report, "Skipped objects: %d\n", evaluation.skipped)
	fmt.Fprintf(&report, "Start: %s\n", start.Format(time.RFC3339))
	fmt.Fprintf(&report, "Duration: %s\n", duration)
	fmt.Fprintf(&report, "Step: %s\n", step)
	fmt.Fprintf(&report, "Seed: %d\n", seed)
	if summary != nil {
		fmt.Fprintf(&report, "Climb steps: %d\n", summary.steps)
		fmt.Fprintf(&report, "Accepted climb steps: %d\n", summary.accepted)
		fmt.Fprintf(&report, "Initial top-10 average km: %.3f\n", summary.initialScoreKM)
		fmt.Fprintf(&report, "Final top-10 average km: %.3f\n", summary.finalScoreKM)
		printOrbitElements(&report, evaluation.orbit.elements)
	}
	if evaluation.firstErr != nil {
		fmt.Fprintf(&report, "First skipped-object error: %v\n", evaluation.firstErr)
	}
	fmt.Fprintln(&report)
	fmt.Fprintf(&report, "Closest approaches: %d\n", reportCount)

	tw := tabwriter.NewWriter(&report, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "Rank\tDistance km\tTime UTC\tNORAD\tName")
	for i, approach := range approaches {
		fmt.Fprintf(
			tw,
			"%d\t%.3f\t%s\t%d\t%s\n",
			i+1,
			approach.distanceKM,
			approach.at.Format(time.RFC3339),
			approach.object.norad,
			approach.object.name,
		)
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	if _, err := io.WriteString(w, report.String()); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}

func printOrbitElements(w io.Writer, elements orbitElements) {
	fmt.Fprintln(w, "Final orbit elements:")
	fmt.Fprintf(w, "  Inclination deg: %.6f\n", elements.inclinationDeg)
	fmt.Fprintf(w, "  RAAN deg: %.6f\n", elements.raanDeg)
	fmt.Fprintf(w, "  Eccentricity: %.8f\n", elements.eccentricity)
	fmt.Fprintf(w, "  Argument of perigee deg: %.6f\n", elements.argPerigeeDeg)
	fmt.Fprintf(w, "  Mean anomaly deg: %.6f\n", elements.meanAnomalyDeg)
	fmt.Fprintf(w, "  Mean motion rev/day: %.8f\n", elements.meanMotionRevDay)
}
