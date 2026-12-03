# Citation

The machine-readable citation is
[`CITATION.cff`](https://github.com/lawRathod/GoDES/blob/main/CITATION.cff). GitHub renders it as
"Cite this repository".

## BibTeX

```bibtex
@software{godes,
  author  = {Rathod, Prateek},
  title   = {GoDES: Deterministic, Replayable Discrete-Event Simulation for Go},
  year    = {2026},
  version = {0.1.0},
  url     = {https://github.com/lawRathod/GoDES},
  license = {MIT}
}
```

Replace the title/author fields with the final thesis citation when it is available. The
`CITATION.cff` `preferred-citation` block is the place for the paper or thesis entry, so the
software citation stays stable while the paper changes.

## What to cite

- **The software:** the release you actually ran, with its version/DOI.
- **The result:** the thesis section and the record in the artifact bundle, not the README.
- **The cluster leg:** state that it is a repetition (`N` of `M`), not a seeded replay.

## Versioning

`CITATION.cff`, `CHANGELOG.md` and the git tag must agree. A release is a tag plus an artifact,
not a moving `main`.
