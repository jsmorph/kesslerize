# Development Notes

## Sources

| Subject | Source | Note |
| --- | --- | --- |
| Project sketch | [Experiment Notes](/home/somebody/src/kesslerize/notes.md) | The initial command reads a local TLE catalog and runs an orbit-risk experiment. |
| Propagation library | <https://pkg.go.dev/github.com/morphism/sgp4go> | `NewTLE` parses the two TLE element lines, and `Prop` returns ECI position for a requested time. |
| S2 geometry | <https://pkg.go.dev/github.com/golang/geo/s2> | `CellIDFromLatLng`, `Parent`, and `AllNeighbors` provide the in-memory spatial index. |
| S2 cell sizes | <https://s2geometry.io/resources/s2cell_statistics.html> | Level 7 cells are a reasonable first index scale for LEO catalog pruning. |
| Starlink catalog | <https://celestrak.org/NORAD/elements/gp.php?GROUP=starlink&FORMAT=tle> | This unauthenticated CelesTrak feed is a practical first catalog for local experiments. |

## Decisions

The first `run` command samples one orbit from the input catalog instead of generating synthetic orbital elements.  This keeps the first executable path tied to measured objects and avoids choosing orbital sampling ranges before the propagation and distance-ranking path works.

Distance ranking uses the minimum ECI separation for each other catalog object over the requested time window.  The report therefore lists objects, not adjacent one-second events from the same object.  The `--close-approach` threshold limits scoring and reporting to approaches at or below that distance.

The command uses only the Go standard library plus the SGP4 package named in the project notes.  CLI parsing uses `flag` to keep the first command small.

The hill-climbing mode starts from the sampled catalog orbit and evaluates one random neighboring orbit per step.  A candidate replaces the current orbit only when it reduces the filled top-N average, where N comes from `-top`: real close approaches inside the threshold plus threshold-distance fillers for missing slots.  The mutated orbit uses `sgp4go.TLE.Set` rather than rewriting TLE text.

The S2 index is opt-in through `--s2-index LEVEL` and only applies during hill climbing.  The index stores catalog positions by S2 cell for each sampled tick, using the ECI position direction as the spherical coordinate and ignoring altitude.  Candidate evaluation covers the S2 cells intersecting the close-approach cap, then applies the exact ECI distance threshold; final reporting still uses the exact all-object scan.

The TUI mode repeatedly samples and climbs candidate orbits, using the first iteration as the initial score to beat.  A later orbit replaces the displayed best orbit only when its filled top-N average is lower.  The TUI redraws a plain ASCII bar chart in place and uses the close-approach threshold as the fixed bar limit.

The Makefile builds the binary into `bin/kesslerize`.  The download target fetches the CelesTrak Starlink TLE catalog into `starlink.tle` by default.  The run target uses that same file by default and accepts `TLE`, `CLIMB`, `S2_INDEX`, and `CLOSE_APPROACH` overrides.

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
- [x] Add an opt-in S2 index for hill-climbing evaluations.
- [x] Add close-approach thresholding for scoring and reporting.
- [x] Add continuous TUI search mode.
