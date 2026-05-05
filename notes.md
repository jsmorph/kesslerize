
A simple experiment to assess LEO orbital risks.  We are interested in
orbital regimes to avoid to reduce risks.  We frame the task as the
inverse: A program that searches for an orbit that is likely to result
in a collision that itself would generate debris that would cause more
collisions recursively.

We'll need the current catalog of TLEs for LEO.

Use https://github.com/morphism/sgp4go.  Can use as a subproject if you need to modify it.

Example use:

```Shell
# Get LEO TLEs
kesslerize download-catalog
# Start search
kesslerize run
```

The `run` subcommand prints out occasional log lines with statistics
about the orbits it has expored.


