# Artifact

A thesis claim is only reproducible if the records travel with the release. The repository ignores
`out/`; the release asset is the durable copy.

## Build the bundle

```sh
make artifact
```

This writes:

```text
out/godes-thesis-records-<date>.tar.zst
out/godes-thesis-records-<date>.sha256
```

The bundle contains `out/thesis/` — the `record.json` rows, the CSV sidecars (`lifecycle.csv`,
`metastable.csv`) and the run directories. Nothing in the bundle is generated from a post-hoc
summary; it is what the benches wrote.

## Attach it to a release

1. Create the tag `v0.1.0-thesis` that the reproduction appendix names, matching `CITATION.cff`.
2. Attach the archive and the `.sha256` file to the GitHub release.
3. Attach the thesis PDF when it is public.
4. Put the release URL in `CITATION.cff` (`url` / `preferred-citation`) and in the README.
5. If a DOI is minted (Zenodo/Software Heritage), add its badge and update `CITATION.cff`.

## What the bundle lets a reader do

```text
claim in a thesis table
  -> entry in THESIS.md
  -> command in EXPERIMENTS.md or `go tool godes repro <experiment>`
  -> run directory in the bundle
  -> record.json: checks, series, details
  -> REPRODUCTION-REPORT.md: measured vs thesis
```

That chain is the artifact. A table without a record is a claim; a record without a command is not
reproducible; a command without a world is a different experiment.
