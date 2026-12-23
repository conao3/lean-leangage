# leangage for Python

The Python server library (`leangage`: `Kernel`, `Storage`, `MemoryEngine`, `Service`, `service`,
`Verifier`, `issue`, `handle`, `serve`) and PostgreSQL engine (`leangage.pg`: `PgEngine`, `Config`,
`lockdown`, `testing`) for kernels proved in Lean 4 and generated to Python by
[leanfran](https://github.com/conao3/lean-leanfran).

```sh
uv add leangage
```

See the [repository README](https://github.com/conao3/lean-leangage#readme) for an end-to-end
example and the [service guide](https://github.com/conao3/lean-leangage/blob/master/docs/service.md)
for wiring generated `run` and `loadRun` functions with `leangage.service`.
