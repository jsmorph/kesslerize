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
	"strings"
	"text/tabwriter"
	"time"

	sgp4go "github.com/morphism/sgp4go"
)

type object struct {
	name  string
	line1 string
	line2 string
	tle   *sgp4go.TLE
	norad int
}

type closestApproach struct {
	object     object
	distanceKM float64
	at         time.Time
}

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

	approaches, skipped, firstErr, err := findClosestApproaches(objects, sampledIndex, start, *duration, *step)
	if err != nil {
		return err
	}
	sort.Slice(approaches, func(i, j int) bool {
		return approaches[i].distanceKM < approaches[j].distanceKM
	})

	reportCount := min(*top, len(approaches))
	return printRunReport(stdout, sampled, len(objects), len(approaches), skipped, firstErr, start, *duration, *step, *seed, reportCount, approaches[:reportCount])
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
			name := pendingName
			if name == "" {
				name = fmt.Sprintf("NORAD %d", tle.NoradCatNum())
			}
			objects = append(objects, object{
				name:  name,
				line1: line1,
				line2: line,
				tle:   tle,
				norad: tle.NoradCatNum(),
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

func findClosestApproaches(objects []object, sampledIndex int, start time.Time, duration, step time.Duration) ([]closestApproach, int, error, error) {
	sampled := objects[sampledIndex]
	times := sampleTimes(start, duration, step)
	sampledPositions := make([]sgp4go.Vect, len(times))

	for i, t := range times {
		eph, err := sampled.tle.Prop(t)
		if err != nil {
			return nil, 0, nil, fmt.Errorf("propagate sampled object %d at %s: %w", sampled.norad, t.Format(time.RFC3339), err)
		}
		sampledPositions[i] = eph.ECI
	}

	var approaches []closestApproach
	var skipped int
	var firstErr error
	for i, obj := range objects {
		if i == sampledIndex {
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

func printRunReport(w io.Writer, sampled object, catalogCount, evaluated, skipped int, firstErr error, start time.Time, duration, step time.Duration, seed int64, reportCount int, approaches []closestApproach) error {
	var report strings.Builder
	fmt.Fprintf(&report, "Sampled orbit: %s\n", sampled.name)
	fmt.Fprintf(&report, "NORAD: %d\n", sampled.norad)
	fmt.Fprintf(&report, "Catalog objects: %d\n", catalogCount)
	fmt.Fprintf(&report, "Compared objects: %d\n", evaluated)
	fmt.Fprintf(&report, "Skipped objects: %d\n", skipped)
	fmt.Fprintf(&report, "Start: %s\n", start.Format(time.RFC3339))
	fmt.Fprintf(&report, "Duration: %s\n", duration)
	fmt.Fprintf(&report, "Step: %s\n", step)
	fmt.Fprintf(&report, "Seed: %d\n", seed)
	if firstErr != nil {
		fmt.Fprintf(&report, "First skipped-object error: %v\n", firstErr)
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
