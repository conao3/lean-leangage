# leangage for Rust

The server library (`Kernel`, `Storage`, `MemoryEngine`, `Service`, `Served`, `token`, `http`)
that runs a kernel proved in Lean 4 and generated to Rust by
[leanfran](https://github.com/conao3/lean-leanfran) behind HTTP.

```sh
cargo add leangage
```

See the [repository README](https://github.com/conao3/lean-leangage#readme) for an end-to-end
example and the [service guide](https://github.com/conao3/lean-leangage/blob/master/docs/service.md)
for wiring generated `run` and `loadRun` functions with `Service` and `Served`.
