# Development Notes

## Sources

| Subject | Source | Note |
| --- | --- | --- |
| Project sketch | [Experiment Notes](/home/somebody/src/kesslerize/notes.md) | The initial command reads a local TLE catalog and runs an orbit-risk experiment. |
| Propagation library | <https://pkg.go.dev/github.com/morphism/sgp4go> | `NewTLE` parses the two TLE element lines, and `Prop` returns ECI position for a requested time. |
| Starlink catalog | <https://celestrak.org/NORAD/elements/gp.php?GROUP=starlink&FORMAT=tle> | This unauthenticated CelesTrak feed is a practical first catalog for local experiments. |

## Decisions

The first `run` command samples one orbit from the input catalog instead of generating synthetic orbital elements.  This keeps the first executable path tied to measured objects and avoids choosing orbital sampling ranges before the propagation and distance-ranking path works.

Distance ranking uses the minimum ECI separation for each other catalog object over the requested time window.  The report therefore lists objects, not adjacent one-second events from the same object.

The command uses only the Go standard library plus the SGP4 package named in the project notes.  CLI parsing uses `flag` to keep the first command small.

The hill-climbing mode starts from the sampled catalog orbit and evaluates one random neighboring orbit per step.  A candidate replaces the current orbit only when it reduces the average distance of the ten closest approaches.  The mutated orbit uses `sgp4go.TLE.Set` rather than rewriting TLE text.

The Makefile builds the binary into `bin/kesslerize`.  The download target fetches the CelesTrak Starlink TLE catalog into `starlink.tle` by default.  The run target uses that same file by default and accepts `TLE` and `CLIMB` overrides.

## Plan

- [x] Create a minimal Go module.
- [x] Add the `run` subcommand.
- [x] Parse named and unnamed TLE records.
- [x] Sample a catalog orbit, propagate it, and rank closest approaches.
- [x] Build and test the command.
- [x] Add a tight `.gitignore`.
- [x] Add `build` and `run` Makefile targets.
- [x] Add a `download` Makefile target for the Starlink TLE catalog.
- [x] Add optional hill-climbing for sampled orbits.
