# cmd

**Layer:** cmd (rank 0, top of the stack)

The `cmd/san` entrypoint parses flags, wires dependencies, and selects the host:
`tui.Run` for interactive sessions, `cli.Print` for print mode, or
`acp.Run` for `san acp`. Host packages own execution after dispatch.

See [Testing CLI startup modes](../operations/cli-startup.md) for expected
startup behavior and [`package-map.md`](package-map.md)
for the authoritative layer assignment.
