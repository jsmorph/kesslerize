package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/golang/geo/s1"
	"github.com/golang/geo/s2"
	sgp4go "github.com/morphism/sgp4go"
)

type object struct {
	name      string
	line1     string
	line2     string
	elements  orbitElements
	tle       *sgp4go.TLE
	norad     int
	synthetic bool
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
	usedS2Index    bool
	s2IndexLevel   int
}

type s2TickIndex struct {
	objects  []object
	level    int
	ticks    []map[s2.CellID][]indexedPosition
	skipped  int
	firstErr error
}

type indexedPosition struct {
	objectIndex int
	position    sgp4go.Vect
}

type catalogLEOSampler struct {
	objects []object
	anchors []catalogLEOAnchor
}

type catalogLEOAnchor struct {
	objectIndex       int
	perigeeAltitudeKM float64
	apogeeAltitudeKM  float64
	inclinationDeg    float64
}

type runOptions struct {
	duration        time.Duration
	step            time.Duration
	top             int
	closeApproachKM float64
	seed            int64
	target          int
	climbSteps      int
	s2IndexLevel    int
	start           time.Time
	tui             bool
	randomLEO       bool
	leoSampler      *catalogLEOSampler
}

type tuiState struct {
	iteration       int
	bestIteration   int
	promoted        bool
	current         orbitEvaluation
	best            orbitEvaluation
	bestSummary     *climbSummary
	metricHistory   []tuiMetricSample
	catalogCount    int
	closeApproachKM float64
	top             int
	start           time.Time
	duration        time.Duration
	step            time.Duration
}

type tuiMetricSample struct {
	iteration int
	scoreKM   float64
}

const (
	disabledS2Index                  = -1
	noCatalogObjectIndex             = -1
	earthRadiusKM                    = 6371.0
	wgs84EquatorialRadiusKM          = 6378.137
	earthGravitationalParameterKM3S2 = 398600.4418
	secondsPerDay                    = 86400.0
	syntheticLEOMinAltitudeKM        = 300.0
	syntheticLEOMaxAltitudeKM        = 2000.0
	syntheticLEOMinAltitudeGapKM     = 1.0
	syntheticLEOMaxEccentricity      = 0.02
	tuiMetricHistoryLimit            = 10
	tuiBarWidth                      = 50
)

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
	fmt.Fprintln(w, "  run    evaluate one orbit and rank closest approaches")
}

func runCommand(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)

	tlePath := fs.String("tle", "", "path to a TLE file")
	duration := fs.Duration("duration", 2*time.Hour, "propagation duration")
	step := fs.Duration("step", time.Second, "propagation time step")
	top := fs.Int("top", 10, "number of closest approaches to report")
	closeApproachText := fs.String("close-approach", "1000km", "maximum close-approach distance to score and report")
	seed := fs.Int64("seed", time.Now().UnixNano(), "random seed for catalog sampling and generated orbits")
	target := fs.Int("target", 0, "NORAD catalog number to evaluate, or template when -random-leo is set")
	climbSteps := fs.Int("climb", 0, "hill-climbing steps to run before reporting")
	s2IndexLevel := fs.Int("s2-index", disabledS2Index, "S2 cell level to use for hill-climbing index")
	tui := fs.Bool("tui", false, "run a continuous terminal UI search")
	randomLEO := fs.Bool("random-leo", false, "generate a synthetic LEO orbit instead of sampling a catalog orbit")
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
	closeApproachKM, err := parseDistanceKM(*closeApproachText)
	if err != nil {
		return fmt.Errorf("parse -close-approach: %w", err)
	}
	if closeApproachKM <= 0 {
		return errors.New("-close-approach must be greater than zero")
	}
	if *climbSteps < 0 {
		return errors.New("-climb must be greater than or equal to zero")
	}
	if *s2IndexLevel != disabledS2Index && (*s2IndexLevel < 0 || *s2IndexLevel > s2.MaxLevel) {
		return fmt.Errorf("-s2-index must be between 0 and %d", s2.MaxLevel)
	}
	if *s2IndexLevel != disabledS2Index && *climbSteps == 0 {
		return errors.New("-s2-index requires -climb greater than zero")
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

	options := runOptions{
		duration:        *duration,
		step:            *step,
		top:             *top,
		closeApproachKM: closeApproachKM,
		seed:            *seed,
		target:          *target,
		climbSteps:      *climbSteps,
		s2IndexLevel:    *s2IndexLevel,
		start:           start,
		tui:             *tui,
		randomLEO:       *randomLEO,
	}
	if options.randomLEO {
		options.leoSampler, err = buildCatalogLEOSampler(objects)
		if err != nil {
			return err
		}
	}

	times := sampleTimes(options.start, options.duration, options.step)
	var s2Index *s2TickIndex
	if options.s2IndexLevel != disabledS2Index {
		s2Index, err = buildS2TickIndex(objects, times, options.s2IndexLevel)
		if err != nil {
			return err
		}
	}

	if options.tui {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return runTUI(ctx, stdout, objects, times, s2Index, options, 0)
	}

	rng := rand.New(rand.NewSource(options.seed))
	sampled, sampledIndex, err := selectRunObject(objects, options, 1, rng)
	if err != nil {
		return err
	}

	evaluation, summary, err := evaluateRun(objects, sampled, sampledIndex, times, *seed, *climbSteps, *top, s2Index, closeApproachKM)
	if err != nil {
		return err
	}

	reportCount := min(*top, len(evaluation.approaches))
	return printRunReport(stdout, evaluation, summary, len(objects), closeApproachKM, start, *duration, *step, *seed, *top, reportCount, evaluation.approaches[:reportCount])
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

func parseDistanceKM(value string) (float64, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	value = strings.TrimSuffix(value, "km")
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, errors.New("empty distance")
	}
	return strconv.ParseFloat(value, 64)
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

func selectRunObject(objects []object, options runOptions, iteration int, rng *rand.Rand) (object, int, error) {
	if options.randomLEO {
		return generateRandomLEOObject(options.leoSampler, options.target, rng)
	}
	if iteration == 1 && options.target > 0 {
		return selectObject(objects, options.target, 0)
	}

	index := rng.Intn(len(objects))
	return objects[index], index, nil
}

func buildCatalogLEOSampler(objects []object) (*catalogLEOSampler, error) {
	anchors := catalogLEOAnchors(objects, syntheticLEOMaxEccentricity)
	if len(anchors) == 0 {
		anchors = catalogLEOAnchors(objects, math.Inf(1))
	}
	if len(anchors) == 0 {
		return nil, errors.New("no catalog objects fit the LEO sampler altitude range")
	}

	return &catalogLEOSampler{
		objects: objects,
		anchors: anchors,
	}, nil
}

func catalogLEOAnchors(objects []object, maxEccentricity float64) []catalogLEOAnchor {
	anchors := make([]catalogLEOAnchor, 0, len(objects))
	for i, obj := range objects {
		anchor, ok := catalogLEOAnchorForObject(i, obj, maxEccentricity)
		if ok {
			anchors = append(anchors, anchor)
		}
	}
	return anchors
}

func catalogLEOAnchorForObject(index int, obj object, maxEccentricity float64) (catalogLEOAnchor, bool) {
	perigeeAltitudeKM, apogeeAltitudeKM := orbitAltitudeRangeKM(obj.elements)
	if invalidFloat(perigeeAltitudeKM) || invalidFloat(apogeeAltitudeKM) {
		return catalogLEOAnchor{}, false
	}
	if perigeeAltitudeKM < syntheticLEOMinAltitudeKM || apogeeAltitudeKM > syntheticLEOMaxAltitudeKM {
		return catalogLEOAnchor{}, false
	}
	if apogeeAltitudeKM < perigeeAltitudeKM || obj.elements.eccentricity > maxEccentricity {
		return catalogLEOAnchor{}, false
	}

	return catalogLEOAnchor{
		objectIndex:       index,
		perigeeAltitudeKM: perigeeAltitudeKM,
		apogeeAltitudeKM:  apogeeAltitudeKM,
		inclinationDeg:    obj.elements.inclinationDeg,
	}, true
}

func generateRandomLEOObject(sampler *catalogLEOSampler, target int, rng *rand.Rand) (object, int, error) {
	if sampler == nil {
		return object{}, 0, errors.New("missing LEO sampler")
	}

	anchor, err := sampler.selectAnchor(target, rng)
	if err != nil {
		return object{}, 0, err
	}
	template := sampler.objects[anchor.objectIndex]

	generated, err := objectWithElements(template, randomCatalogLEOElements(anchor, rng))
	if err != nil {
		return object{}, 0, fmt.Errorf("create random LEO orbit: %w", err)
	}

	generated.name = fmt.Sprintf("Random LEO orbit from %s", template.name)
	generated.norad = 0
	generated.synthetic = true
	return generated, noCatalogObjectIndex, nil
}

func (sampler *catalogLEOSampler) selectAnchor(target int, rng *rand.Rand) (catalogLEOAnchor, error) {
	if target > 0 {
		for _, anchor := range sampler.anchors {
			if sampler.objects[anchor.objectIndex].norad == target {
				return anchor, nil
			}
		}
		for i, obj := range sampler.objects {
			if obj.norad != target {
				continue
			}
			anchor, ok := catalogLEOAnchorForObject(i, obj, math.Inf(1))
			if ok {
				return anchor, nil
			}
		}
		return catalogLEOAnchor{}, fmt.Errorf("target NORAD catalog number %d is not available as a LEO sampling anchor", target)
	}

	return sampler.anchors[rng.Intn(len(sampler.anchors))], nil
}

func evaluateRun(objects []object, sampled object, sampledIndex int, times []time.Time, seed int64, climbSteps, objectiveCount int, s2Index *s2TickIndex, closeApproachKM float64) (orbitEvaluation, *climbSummary, error) {
	if s2Index != nil {
		return evaluateRunWithS2Index(sampled, sampledIndex, times, seed, climbSteps, objectiveCount, s2Index, closeApproachKM)
	}

	initial, err := evaluateOrbit(objects, sampled, sampledIndex, times, objectiveCount, closeApproachKM)
	if err != nil {
		return orbitEvaluation{}, nil, err
	}
	if climbSteps == 0 {
		return initial, nil, nil
	}

	final, summary, err := climbOrbit(initial, seed, climbSteps, func(candidate object) (orbitEvaluation, error) {
		return evaluateOrbit(objects, candidate, sampledIndex, times, objectiveCount, closeApproachKM)
	})
	if err != nil {
		return orbitEvaluation{}, nil, err
	}
	return final, summary, nil
}

func evaluateRunWithS2Index(sampled object, sampledIndex int, times []time.Time, seed int64, climbSteps, objectiveCount int, s2Index *s2TickIndex, closeApproachKM float64) (orbitEvaluation, *climbSummary, error) {
	initialIndexed, err := evaluateOrbitWithS2Index(sampled, sampledIndex, s2Index, times, objectiveCount, closeApproachKM)
	if err != nil {
		return orbitEvaluation{}, nil, err
	}

	finalIndexed, summary, err := climbOrbit(initialIndexed, seed, climbSteps, func(candidate object) (orbitEvaluation, error) {
		return evaluateOrbitWithS2Index(candidate, sampledIndex, s2Index, times, objectiveCount, closeApproachKM)
	})
	if err != nil {
		return orbitEvaluation{}, nil, err
	}

	summary.usedS2Index = true
	summary.s2IndexLevel = s2Index.level
	return finalIndexed, summary, nil
}

func evaluateOrbit(objects []object, candidate object, skipIndex int, times []time.Time, objectiveCount int, closeApproachKM float64) (orbitEvaluation, error) {
	approaches, skipped, firstErr, err := findClosestApproaches(objects, candidate, skipIndex, times, closeApproachKM)
	if err != nil {
		return orbitEvaluation{}, err
	}
	sort.Slice(approaches, func(i, j int) bool {
		return approaches[i].distanceKM < approaches[j].distanceKM
	})

	score, err := filledAverageClosestDistance(approaches, objectiveCount, closeApproachKM)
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

func buildS2TickIndex(objects []object, times []time.Time, level int) (*s2TickIndex, error) {
	index := &s2TickIndex{
		objects: objects,
		level:   level,
		ticks:   make([]map[s2.CellID][]indexedPosition, len(times)),
	}
	for i := range index.ticks {
		index.ticks[i] = make(map[s2.CellID][]indexedPosition)
	}

	for objectIndex, obj := range objects {
		positions := make([]sgp4go.Vect, len(times))
		failed := false
		for tick, t := range times {
			eph, err := obj.tle.Prop(t)
			if err != nil {
				index.skipped++
				if index.firstErr == nil {
					index.firstErr = fmt.Errorf("propagate object %d at %s: %w", obj.norad, t.Format(time.RFC3339), err)
				}
				failed = true
				break
			}
			positions[tick] = eph.ECI
		}
		if failed {
			continue
		}

		for tick, position := range positions {
			cell := s2CellIDForPosition(position, level)
			index.ticks[tick][cell] = append(index.ticks[tick][cell], indexedPosition{
				objectIndex: objectIndex,
				position:    position,
			})
		}
	}

	return index, nil
}

func evaluateOrbitWithS2Index(candidate object, skipIndex int, index *s2TickIndex, times []time.Time, objectiveCount int, closeApproachKM float64) (orbitEvaluation, error) {
	bestByObject := make(map[int]closestApproach)

	for tick, t := range times {
		eph, err := candidate.tle.Prop(t)
		if err != nil {
			return orbitEvaluation{}, fmt.Errorf("propagate candidate orbit %d at %s: %w", candidate.norad, t.Format(time.RFC3339), err)
		}

		for _, indexed := range index.nearbyPositions(tick, eph.ECI, closeApproachKM) {
			if indexed.objectIndex == skipIndex {
				continue
			}
			d := distanceKM(eph.ECI, indexed.position)
			if d > closeApproachKM {
				continue
			}
			best, ok := bestByObject[indexed.objectIndex]
			if !ok || d < best.distanceKM {
				bestByObject[indexed.objectIndex] = closestApproach{
					object:     index.objects[indexed.objectIndex],
					distanceKM: d,
					at:         t,
				}
			}
		}
	}

	approaches := make([]closestApproach, 0, len(bestByObject))
	for _, approach := range bestByObject {
		approaches = append(approaches, approach)
	}
	sort.Slice(approaches, func(i, j int) bool {
		return approaches[i].distanceKM < approaches[j].distanceKM
	})

	score, err := filledAverageClosestDistance(approaches, objectiveCount, closeApproachKM)
	if err != nil {
		return orbitEvaluation{}, err
	}

	return orbitEvaluation{
		orbit:      candidate,
		approaches: approaches,
		skipped:    index.skipped,
		firstErr:   index.firstErr,
		scoreKM:    score,
	}, nil
}

func runTUI(ctx context.Context, w io.Writer, objects []object, times []time.Time, s2Index *s2TickIndex, options runOptions, maxIterations int) (err error) {
	rng := rand.New(rand.NewSource(options.seed))
	var best orbitEvaluation
	var bestSummary *climbSummary
	var bestIteration int
	var metricHistory []tuiMetricSample
	haveBest := false

	if _, err := io.WriteString(w, "\x1b[?25l"); err != nil {
		return fmt.Errorf("write TUI: %w", err)
	}
	cursorHidden := true
	defer func() {
		if cursorHidden {
			err = errors.Join(err, showTUICursor(w))
		}
	}()

	for iteration := 1; ; iteration++ {
		select {
		case <-ctx.Done():
			if err := showTUICursor(w); err != nil {
				return err
			}
			cursorHidden = false
			if haveBest {
				return printTUIBestOrbitElements(w, best)
			}
			return nil
		default:
		}

		sampled, sampledIndex, err := selectRunObject(objects, options, iteration, rng)
		if err != nil {
			return err
		}

		evaluation, summary, err := evaluateRun(
			objects,
			sampled,
			sampledIndex,
			times,
			options.seed+int64(iteration-1),
			options.climbSteps,
			options.top,
			s2Index,
			options.closeApproachKM,
		)
		if err != nil {
			return err
		}

		promoted := false
		if !haveBest || evaluation.scoreKM < best.scoreKM {
			best = evaluation
			bestSummary = summary
			bestIteration = iteration
			haveBest = true
			promoted = true
		}
		metricHistory = appendMetricHistory(metricHistory, tuiMetricSample{
			iteration: iteration,
			scoreKM:   evaluation.scoreKM,
		})

		state := tuiState{
			iteration:       iteration,
			bestIteration:   bestIteration,
			promoted:        promoted,
			current:         evaluation,
			best:            best,
			bestSummary:     bestSummary,
			metricHistory:   metricHistory,
			catalogCount:    len(objects),
			closeApproachKM: options.closeApproachKM,
			top:             options.top,
			start:           options.start,
			duration:        options.duration,
			step:            options.step,
		}
		if err := renderTUI(w, state); err != nil {
			return err
		}

		if maxIterations > 0 && iteration >= maxIterations {
			return nil
		}
	}
}

func appendMetricHistory(history []tuiMetricSample, sample tuiMetricSample) []tuiMetricSample {
	history = append(history, sample)
	if len(history) <= tuiMetricHistoryLimit {
		return history
	}

	next := make([]tuiMetricSample, tuiMetricHistoryLimit)
	copy(next, history[len(history)-tuiMetricHistoryLimit:])
	return next
}

func showTUICursor(w io.Writer) error {
	if _, err := io.WriteString(w, "\x1b[?25h\n"); err != nil {
		return fmt.Errorf("write TUI: %w", err)
	}
	return nil
}

func printTUIBestOrbitElements(w io.Writer, best orbitEvaluation) error {
	var out strings.Builder
	fmt.Fprintln(&out, "Best orbit on interrupt:")
	fmt.Fprintf(&out, "Name: %s\n", best.orbit.name)
	printOrbitNORAD(&out, best.orbit)
	fmt.Fprintf(&out, "Filled top score km: %s\n", formatScoreKM(best.scoreKM))
	printOrbitElements(&out, "Best orbit elements:", best.orbit.elements)
	if _, err := io.WriteString(w, out.String()); err != nil {
		return fmt.Errorf("write TUI: %w", err)
	}
	return nil
}

func renderTUI(w io.Writer, state tuiState) error {
	var out strings.Builder
	out.WriteString("\x1b[H\x1b[2J")
	fmt.Fprintln(&out, "Kesslerize TUI")
	fmt.Fprintf(&out, "Iteration: %d\n", state.iteration)
	fmt.Fprintf(&out, "Promoted this iteration: %t\n", state.promoted)
	fmt.Fprintf(&out, "Best iteration: %d\n", state.bestIteration)
	fmt.Fprintf(&out, "Best orbit: %s\n", state.best.orbit.name)
	fmt.Fprint(&out, "Best ")
	printOrbitNORAD(&out, state.best.orbit)
	fmt.Fprintf(&out, "Best filled top-%d average km: %s\n", state.top, formatScoreKM(state.best.scoreKM))
	fmt.Fprintf(&out, "Current orbit: %s\n", state.current.orbit.name)
	fmt.Fprintf(&out, "Current filled top-%d average km: %s\n", state.top, formatScoreKM(state.current.scoreKM))
	fmt.Fprintf(&out, "Catalog objects: %d\n", state.catalogCount)
	fmt.Fprintf(&out, "Tracked objects: %d\n", trackedObjectCount(state.catalogCount, state.best.skipped))
	fmt.Fprintf(&out, "Close approach threshold km: %.3f\n", state.closeApproachKM)
	fmt.Fprintf(&out, "Window: %s to %s\n", state.start.Format(time.RFC3339), state.start.Add(state.duration).Format(time.RFC3339))
	fmt.Fprintf(&out, "Step: %s\n", state.step)
	if state.bestSummary != nil {
		fmt.Fprintf(&out, "Climb steps: %d\n", state.bestSummary.steps)
		fmt.Fprintf(&out, "Accepted climb steps: %d\n", state.bestSummary.accepted)
		if state.bestSummary.usedS2Index {
			fmt.Fprintf(&out, "S2 index level: %d\n", state.bestSummary.s2IndexLevel)
		}
	}
	fmt.Fprintln(&out)

	approaches := state.best.approaches
	reportCount := min(state.top, len(approaches))
	fmt.Fprintf(&out, "Top %d close approaches\n", reportCount)
	if reportCount == 0 {
		fmt.Fprintln(&out, "No close approaches within threshold.")
	} else {
		for i, approach := range approaches[:reportCount] {
			bar := closeApproachBar(approach.distanceKM, state.closeApproachKM, tuiBarWidth)
			fmt.Fprintf(
				&out,
				"%2d %-*s %8.3f km  %5d  %s\n",
				i+1,
				tuiBarWidth,
				bar,
				approach.distanceKM,
				approach.object.norad,
				clipString(approach.object.name, 32),
			)
		}
	}
	fmt.Fprintln(&out)
	fmt.Fprintln(&out, "Last 10 metric values")
	if len(state.metricHistory) == 0 {
		fmt.Fprintln(&out, "No metric values yet.")
	} else {
		for _, sample := range state.metricHistory {
			bar := closeApproachBar(sample.scoreKM, state.closeApproachKM, tuiBarWidth)
			fmt.Fprintf(
				&out,
				"%2d %-*s %8.3f km\n",
				sample.iteration,
				tuiBarWidth,
				bar,
				sample.scoreKM,
			)
		}
	}
	fmt.Fprintln(&out)
	fmt.Fprintln(&out, "Press Ctrl-C to stop.")

	if _, err := io.WriteString(w, out.String()); err != nil {
		return fmt.Errorf("write TUI: %w", err)
	}
	return nil
}

func closeApproachBar(distanceKM, closeApproachKM float64, width int) string {
	if closeApproachKM <= 0 || width <= 0 {
		return ""
	}

	fraction := clamp(distanceKM/closeApproachKM, 0, 1)
	n := int(math.Round(fraction * float64(width)))
	if n == 0 && distanceKM <= closeApproachKM {
		n = 1
	}
	return strings.Repeat("#", n)
}

func clipString(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	if limit <= 0 {
		return ""
	}
	return value[:limit]
}

func (index *s2TickIndex) nearbyPositions(tick int, position sgp4go.Vect, closeApproachKM float64) []indexedPosition {
	cells := closeApproachCells(position, index.level, closeApproachKM)
	var positions []indexedPosition
	for _, c := range cells {
		positions = append(positions, index.ticks[tick][c]...)
	}
	return positions
}

func closeApproachCells(position sgp4go.Vect, level int, closeApproachKM float64) []s2.CellID {
	angle := closeApproachAngle(closeApproachKM)
	cap := s2.CapFromCenterAngle(s2.PointFromCoords(position.X, position.Y, position.Z), angle)
	coverer := &s2.RegionCoverer{
		MinLevel: level,
		MaxLevel: level,
		LevelMod: 1,
		MaxCells: 1024,
	}
	return coverer.Covering(cap)
}

func closeApproachAngle(closeApproachKM float64) s1.Angle {
	ratio := min(closeApproachKM/(2*earthRadiusKM), 1)
	return s1.Angle(2*math.Asin(ratio)) * s1.Radian
}

func s2CellIDForPosition(position sgp4go.Vect, level int) s2.CellID {
	lat, lng := sphericalLatLngDegrees(position)
	return s2.CellIDFromLatLng(s2.LatLngFromDegrees(lat, lng)).Parent(level)
}

func sphericalLatLngDegrees(position sgp4go.Vect) (float64, float64) {
	lat := math.Atan2(position.Z, math.Hypot(position.X, position.Y)) * 180 / math.Pi
	lng := math.Atan2(position.Y, position.X) * 180 / math.Pi
	return lat, lng
}

func climbOrbit(initial orbitEvaluation, seed int64, steps int, evaluateCandidate func(object) (orbitEvaluation, error)) (orbitEvaluation, *climbSummary, error) {
	rng := rand.New(rand.NewSource(seed + 1))
	best := initial
	accepted := 0

	for step := 0; step < steps; step++ {
		elements := perturbOrbitElements(best.orbit.elements, rng)
		candidate, err := objectWithElements(best.orbit, elements)
		if err != nil {
			return orbitEvaluation{}, nil, fmt.Errorf("create climb candidate at step %d: %w", step+1, err)
		}

		evaluation, err := evaluateCandidate(candidate)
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
	perigeeAltitudeKM, apogeeAltitudeKM := orbitAltitudeRangeKM(elements)
	if invalidFloat(perigeeAltitudeKM) || invalidFloat(apogeeAltitudeKM) || apogeeAltitudeKM < perigeeAltitudeKM {
		return elements
	}

	inclinationDeg := elements.inclinationDeg
	raanDeg := elements.raanDeg
	argPerigeeDeg := elements.argPerigeeDeg
	meanAnomalyDeg := elements.meanAnomalyDeg

	switch r := rng.Float64(); {
	case r < 0.45:
		raanDeg += rng.NormFloat64() * 2
		argPerigeeDeg += rng.NormFloat64() * 5
		meanAnomalyDeg += rng.NormFloat64() * 10
	case r < 0.85:
		perigeeAltitudeKM += rng.NormFloat64() * 5
		apogeeAltitudeKM += rng.NormFloat64() * 5
		inclinationDeg += rng.NormFloat64() * 0.15
		raanDeg += rng.NormFloat64() * 2
		argPerigeeDeg += rng.NormFloat64() * 5
		meanAnomalyDeg += rng.NormFloat64() * 10
	case r < 0.97:
		perigeeAltitudeKM += rng.NormFloat64() * 25
		apogeeAltitudeKM += rng.NormFloat64() * 25
		inclinationDeg += rng.NormFloat64() * 0.75
		raanDeg += rng.NormFloat64() * 10
		argPerigeeDeg += rng.NormFloat64() * 20
		meanAnomalyDeg += rng.NormFloat64() * 30
	default:
		raanDeg = randomDegrees(rng)
		argPerigeeDeg = randomDegrees(rng)
		meanAnomalyDeg = randomDegrees(rng)
	}

	return orbitElementsFromAltitudeRange(
		perigeeAltitudeKM,
		apogeeAltitudeKM,
		inclinationDeg,
		raanDeg,
		argPerigeeDeg,
		meanAnomalyDeg,
	)
}

func randomCatalogLEOElements(anchor catalogLEOAnchor, rng *rand.Rand) orbitElements {
	altitudeSigmaKM := 25.0
	inclinationSigmaDeg := 0.5
	if rng.Float64() < 0.20 {
		altitudeSigmaKM = 75
		inclinationSigmaDeg = 2
	}

	return orbitElementsFromAltitudeRange(
		anchor.perigeeAltitudeKM+rng.NormFloat64()*altitudeSigmaKM,
		anchor.apogeeAltitudeKM+rng.NormFloat64()*altitudeSigmaKM,
		anchor.inclinationDeg+rng.NormFloat64()*inclinationSigmaDeg,
		randomDegrees(rng),
		randomDegrees(rng),
		randomDegrees(rng),
	)
}

func orbitElementsFromAltitudeRange(perigeeAltitudeKM, apogeeAltitudeKM, inclinationDeg, raanDeg, argPerigeeDeg, meanAnomalyDeg float64) orbitElements {
	perigeeAltitudeKM, apogeeAltitudeKM = normalizeAltitudeRange(perigeeAltitudeKM, apogeeAltitudeKM)
	rp := wgs84EquatorialRadiusKM + perigeeAltitudeKM
	ra := wgs84EquatorialRadiusKM + apogeeAltitudeKM
	semiMajorAxisKM := (rp + ra) / 2
	eccentricity := max((ra-rp)/(ra+rp), 0.0000001)

	return orbitElements{
		inclinationDeg:   clamp(inclinationDeg, 0.001, 179.999),
		raanDeg:          normalizeDegrees(raanDeg),
		eccentricity:     eccentricity,
		argPerigeeDeg:    normalizeDegrees(argPerigeeDeg),
		meanAnomalyDeg:   normalizeDegrees(meanAnomalyDeg),
		meanMotionRevDay: meanMotionRevDay(semiMajorAxisKM),
	}
}

func normalizeAltitudeRange(perigeeAltitudeKM, apogeeAltitudeKM float64) (float64, float64) {
	if apogeeAltitudeKM < perigeeAltitudeKM {
		perigeeAltitudeKM, apogeeAltitudeKM = apogeeAltitudeKM, perigeeAltitudeKM
	}

	perigeeAltitudeKM = clamp(
		perigeeAltitudeKM,
		syntheticLEOMinAltitudeKM,
		syntheticLEOMaxAltitudeKM-syntheticLEOMinAltitudeGapKM,
	)
	maxApogeeAltitudeKM := min(
		syntheticLEOMaxAltitudeKM,
		maxApogeeAltitudeForEccentricity(perigeeAltitudeKM, syntheticLEOMaxEccentricity),
	)
	apogeeAltitudeKM = clamp(
		apogeeAltitudeKM,
		perigeeAltitudeKM+syntheticLEOMinAltitudeGapKM,
		maxApogeeAltitudeKM,
	)
	return perigeeAltitudeKM, apogeeAltitudeKM
}

func maxApogeeAltitudeForEccentricity(perigeeAltitudeKM, maxEccentricity float64) float64 {
	rp := wgs84EquatorialRadiusKM + perigeeAltitudeKM
	return rp*(1+maxEccentricity)/(1-maxEccentricity) - wgs84EquatorialRadiusKM
}

func meanMotionRevDay(semiMajorAxisKM float64) float64 {
	nRadSec := math.Sqrt(earthGravitationalParameterKM3S2 / math.Pow(semiMajorAxisKM, 3))
	return nRadSec * secondsPerDay / (2 * math.Pi)
}

func randomDegrees(rng *rand.Rand) float64 {
	return rng.Float64() * 360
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

func filledAverageClosestDistance(approaches []closestApproach, count int, fillDistanceKM float64) (float64, error) {
	if count <= 0 {
		return 0, errors.New("objective count must be greater than zero")
	}

	n := min(count, len(approaches))
	total := 0.0
	for _, approach := range approaches[:n] {
		total += approach.distanceKM
	}
	total += float64(count-n) * fillDistanceKM
	return total / float64(count), nil
}

func findClosestApproaches(objects []object, candidate object, skipIndex int, times []time.Time, closeApproachKM float64) ([]closestApproach, int, error, error) {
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
		if bestDistance > closeApproachKM {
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

func invalidFloat(value float64) bool {
	return math.IsNaN(value) || math.IsInf(value, 0)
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

func printRunReport(w io.Writer, evaluation orbitEvaluation, summary *climbSummary, catalogCount int, closeApproachKM float64, start time.Time, duration, step time.Duration, seed int64, objectiveCount, reportCount int, approaches []closestApproach) error {
	var report strings.Builder
	if summary == nil {
		if evaluation.orbit.synthetic {
			fmt.Fprintf(&report, "Generated orbit: %s\n", evaluation.orbit.name)
		} else {
			fmt.Fprintf(&report, "Sampled orbit: %s\n", evaluation.orbit.name)
		}
	} else {
		fmt.Fprintf(&report, "Initial orbit: %s\n", summary.initialOrbit.name)
		fmt.Fprintf(&report, "Final orbit: %s\n", evaluation.orbit.name)
	}
	printOrbitNORAD(&report, evaluation.orbit)
	fmt.Fprintf(&report, "Catalog objects: %d\n", catalogCount)
	fmt.Fprintf(&report, "Tracked objects: %d\n", trackedObjectCount(catalogCount, evaluation.skipped))
	fmt.Fprintf(&report, "Compared objects: %d\n", len(evaluation.approaches))
	fmt.Fprintf(&report, "Skipped objects: %d\n", evaluation.skipped)
	fmt.Fprintf(&report, "Close approach threshold km: %.3f\n", closeApproachKM)
	fmt.Fprintf(&report, "Start: %s\n", start.Format(time.RFC3339))
	fmt.Fprintf(&report, "Duration: %s\n", duration)
	fmt.Fprintf(&report, "Step: %s\n", step)
	fmt.Fprintf(&report, "Seed: %d\n", seed)
	if summary != nil {
		fmt.Fprintf(&report, "Climb steps: %d\n", summary.steps)
		fmt.Fprintf(&report, "Accepted climb steps: %d\n", summary.accepted)
		if summary.usedS2Index {
			fmt.Fprintf(&report, "S2 index level: %d\n", summary.s2IndexLevel)
		}
		fmt.Fprintf(&report, "Initial filled top-%d average km: %s\n", objectiveCount, formatScoreKM(summary.initialScoreKM))
		fmt.Fprintf(&report, "Final filled top-%d average km: %s\n", objectiveCount, formatScoreKM(summary.finalScoreKM))
		printOrbitElements(&report, "Final orbit elements:", evaluation.orbit.elements)
	} else if evaluation.orbit.synthetic {
		printOrbitElements(&report, "Orbit elements:", evaluation.orbit.elements)
	}
	if evaluation.firstErr != nil {
		fmt.Fprintf(&report, "First skipped-object error: %v\n", evaluation.firstErr)
	}
	fmt.Fprintln(&report)
	fmt.Fprintf(&report, "Closest approaches within threshold: %d\n", reportCount)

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

func trackedObjectCount(catalogCount, skipped int) int {
	return max(catalogCount-skipped, 0)
}

func formatScoreKM(score float64) string {
	if math.IsInf(score, 1) {
		return "none"
	}
	return fmt.Sprintf("%.3f", score)
}

func printOrbitNORAD(w io.Writer, obj object) {
	if obj.synthetic {
		fmt.Fprintln(w, "NORAD: synthetic")
		return
	}
	fmt.Fprintf(w, "NORAD: %d\n", obj.norad)
}

func printOrbitElements(w io.Writer, title string, elements orbitElements) {
	perigeeAltitudeKM, apogeeAltitudeKM := orbitAltitudeRangeKM(elements)
	fmt.Fprintln(w, title)
	fmt.Fprintf(w, "  Inclination deg: %.6f\n", elements.inclinationDeg)
	fmt.Fprintf(w, "  RAAN deg: %.6f\n", elements.raanDeg)
	fmt.Fprintf(w, "  Eccentricity: %.8f\n", elements.eccentricity)
	fmt.Fprintf(w, "  Argument of perigee deg: %.6f\n", elements.argPerigeeDeg)
	fmt.Fprintf(w, "  Mean anomaly deg: %.6f\n", elements.meanAnomalyDeg)
	fmt.Fprintf(w, "  Mean motion rev/day: %.8f\n", elements.meanMotionRevDay)
	fmt.Fprintf(w, "  Perigee altitude km: %.3f\n", perigeeAltitudeKM)
	fmt.Fprintf(w, "  Apogee altitude km: %.3f\n", apogeeAltitudeKM)
}

func orbitAltitudeRangeKM(elements orbitElements) (float64, float64) {
	nRadSec := elements.meanMotionRevDay * 2 * math.Pi / secondsPerDay
	semiMajorAxisKM := math.Cbrt(earthGravitationalParameterKM3S2 / (nRadSec * nRadSec))
	perigeeAltitudeKM := semiMajorAxisKM*(1-elements.eccentricity) - wgs84EquatorialRadiusKM
	apogeeAltitudeKM := semiMajorAxisKM*(1+elements.eccentricity) - wgs84EquatorialRadiusKM
	return perigeeAltitudeKM, apogeeAltitudeKM
}
