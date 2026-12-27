# seerrmcp

An [MCP](https://modelcontextprotocol.io) server for [Seerr](https://github.com/seerr-team/seerr). It speaks MCP
2026-07-28 over stateless HTTP and still answers older clients.

## Run

```sh
bazel run //cmd/seerrmcp -- --mcp-auth-token "$(openssl rand -hex 32)"
```

The MCP endpoint is `/mcp`, and `/healthz` answers health probes without a token.

| Flag               | Environment variable | Purpose                                         |
| ------------------ | -------------------- | ----------------------------------------------- |
| `--mcp-auth-token` | `MCP_AUTH_TOKEN`     | Bearer token every MCP request must present     |
| `--addr`           | `ADDR`               | Address to listen on, `:8080` unless set        |

## Develop

```sh
bazel test //...
bazel run //:gazelle
```

After a change to `go.mod`, run `env -u GOPRIVATE bazel mod deps --lockfile_mode=update`, because CI rejects a stale
`MODULE.bazel.lock`. A merge to `main` publishes `justinswe/seerrmcp` to Docker Hub, tagged with the commit.
