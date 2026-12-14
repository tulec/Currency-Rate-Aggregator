# Benchmark profile bundle

Run `./scripts/Export-Grade4Profiles.ps1` from the repository root. The script sets `GOCACHE` to the workspace `.gocache`, builds the `internal/service` test binary, profiles the offline `BenchmarkRefreshRates` workload, runs `BenchmarkTTLCacheGet`, and generates CPU and memory allocation summaries with `go tool pprof`.

Each run writes a timestamped ZIP under `.tmp/grade4-profile-bundles/` and keeps its staging files under `.tmp/grade4-profiles-<timestamp>/`. Both paths are ignored by Git. Change the benchmark durations with `-RefreshRatesBenchtime 5s -CacheBenchtime 2s`.

The ZIP contains benchmark logs, Go and host metadata, `.pprof` files, pprof top summaries, and the exact test binary used to create the profiles. Use the bundled binary with `go tool pprof`; profile symbolization and embedded source paths are build-host specific, so a separately rebuilt binary may not resolve the same samples. The benchmarks use local fixtures and do not access external services.
