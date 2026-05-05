# Development Notes

## Sources

| Subject | Source | Note |
| --- | --- | --- |
| Project sketch | [Experiment Notes](/home/somebody/src/kesslerize/notes.md) | The initial command reads a local TLE catalog and runs an orbit-risk experiment. |
| Propagation library | <https://pkg.go.dev/github.com/morphism/sgp4go> | `NewTLE` parses the two TLE element lines, and `Prop` returns ECI position for a requested time. |
| S2 geometry | <https://pkg.go.dev/github.com/golang/geo/s2> | `CellIDFromLatLng`, `Parent`, and `RegionCoverer` provide the in-memory spatial index. |
| S2 cell sizes | <https://s2geometry.io/resources/s2cell_statistics.html> | Level 7 cells are a reasonable first index scale for LEO catalog pruning. |
| Starlink catalog | <https://celestrak.org/NORAD/elements/gp.php?GROUP=starlink&FORMAT=tle> | This unauthenticated CelesTrak feed is a practical first catalog for local experiments. |
| NASA LEO definition | <https://www.nasa.gov/leo-economy/faqs/> | NASA describes low Earth orbit as extending to 2,000 km altitude, which bounds the synthetic generator. |
| WGS 84 Earth radius | <https://earth-info.nga.mil/index.php?action=wgs84&dir=wgs84> | The synthetic generator uses the WGS 84 equatorial radius when converting altitude to orbital elements. |

## Decisions

The first `run` command samples one orbit from the input catalog instead of generating synthetic orbital elements.  This keeps the first executable path tied to measured objects and avoids choosing orbital sampling ranges before the propagation and distance-ranking path works.

Distance ranking uses the minimum ECI separation for each other catalog object over the requested time window.  The report therefore lists objects, not adjacent one-second events from the same object.  The `--close-approach` threshold limits scoring and reporting to approaches at or below that distance.

The command uses only the Go standard library plus the SGP4 package named in the project notes.  CLI parsing uses `flag` to keep the first command small.

The hill-climbing mode starts from the sampled catalog orbit and evaluates one random neighboring orbit per step.  A candidate replaces the current orbit only when it reduces the filled top-N average, where N comes from `-top`: real close approaches inside the threshold plus threshold-distance fillers for missing slots.  The proposal step mutates perigee altitude, apogee altitude, inclination, and angular elements, then derives eccentricity and mean motion from the altitude range.  The mutated orbit uses `sgp4go.TLE.Set` rather than rewriting TLE text.

The S2 index is opt-in through `--s2-index LEVEL` and only applies when hill climbing is enabled.  The index stores catalog positions by S2 cell for each sampled tick, using the ECI position direction as the spherical coordinate and ignoring altitude.  Candidate evaluation covers the S2 cells intersecting the close-approach cap, then applies the exact ECI distance threshold.  When the index is enabled, the baseline, climb candidates, and final report all use the indexed evaluator.

The TUI mode repeatedly samples and climbs candidate orbits, using the first iteration as the initial score to beat.  A later orbit replaces the displayed best orbit only when its filled top-N average is lower.  The TUI redraws plain ASCII bar charts in place and uses the close-approach threshold as the fixed bar limit.  It shows the best orbit's close approaches and the last ten per-iteration metric values.

The `--random-leo` mode generates a synthetic LEO element set and evaluates it against the catalog.  It selects a catalog object in the LEO altitude range as an empirical shell anchor, jitters perigee altitude, apogee altitude, and inclination around that anchor, caps eccentricity at 0.02, derives mean motion from the resulting semi-major axis, and samples angular elements across the full circle.  The generated object clones the anchor's TLE as an SGP4 template so epoch and drag terms remain valid for the propagation library.

The Makefile builds the binary into `bin/kesslerize`.  The download target fetches the CelesTrak Starlink TLE catalog into `starlink.tle` by default.  The run target uses that same file by default and accepts `TLE`, `CLIMB`, `S2_INDEX`, and `CLOSE_APPROACH` overrides.  The default close-approach threshold is 1000 km, and the Makefile defaults the S2 index level to 6.  The TUI target uses `--random-leo` so the continuous search explores generated LEO orbits against the catalog.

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
- [x] Add synthetic random LEO orbit generation.
- [x] Print the best TUI orbit elements on interrupt.
- [x] Add a rolling TUI metric-history chart.
- [x] Replace fixed random LEO sampling with catalog-density sampling.
- [x] Move hill-climb proposals to altitude-derived elements.
- [x] Raise the default close-approach threshold to 1000 km and use S2 level 6 in the Makefile.
