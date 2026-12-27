# seerrmcp

An [MCP](https://modelcontextprotocol.io) server that lets an agent find, request and track films and series in
[Seerr](https://github.com/seerr-team/seerr). It speaks MCP 2026-07-28 over stateless HTTP and still answers older
clients.

## Tools

| Tool             | Purpose                                                                        |
| ---------------- | ------------------------------------------------------------------------------ |
| `search_media`   | Find films and series by title                                                 |
| `discover_media` | List trending, popular or upcoming titles                                      |
| `get_media`      | Read one title: status, seasons, requests, downloads and qualities             |
| `list_requests`  | List the requests made with these tools, with status and download progress      |
| `request_media`  | Request a film, or some or all seasons of a series, in a named quality         |
| `cancel_request` | Withdraw such a request while it still waits for approval                      |

A title is named by one ID, such as `movie:438631` or `tv:1396`, which is its TMDB ID.

## Run

```sh
bazel run //cmd/seerrmcp -- --seerr-url http://seerr:5055 --seerr-user-id 2
```

Set the two secrets, `MCP_AUTH_TOKEN` and `SEERR_API_KEY`, in the environment. Make the token with
`openssl rand -hex 32`. The MCP endpoint is `/mcp`, and
`/healthz` answers health probes without a token.

| Flag               | Environment variable | Purpose                                                        |
| ------------------ | -------------------- | -------------------------------------------------------------- |
| `--mcp-auth-token` | `MCP_AUTH_TOKEN`     | Bearer token of 32 characters or more, sent with every request |
| `--seerr-url`      | `SEERR_URL`          | Address of Seerr                                               |
| `--seerr-api-key`  | `SEERR_API_KEY`      | API key from the Seerr settings                                |
| `--seerr-user-id`  | `SEERR_USER_ID`      | Seerr user the tools act as                                    |
| `--addr`           | `ADDR`               | Address to listen on, `:8080` unless set                       |

Seerr's API key acts as its administrator unless a user is named, so give the tools a user of their own with exactly two
permissions, Request and Advanced Requests. Its requests then wait for a person to approve them in Seerr. Without
Advanced Requests, Seerr ignores the chosen quality. Do not add Manage Requests: it approves every request at once and
lets the tools cancel other people's.

The token may make 5 calls a second, in bursts of up to 30. Requests that other people made in Seerr are not shown, only
the status of the title.

Seerr's separate 4K servers are not used: 4K is one of the qualities a request can name.

## Develop

```sh
bazel test //...
bazel run //:gazelle
```

After a change to `go.mod`, run `env -u GOPRIVATE bazel mod deps --lockfile_mode=update`, because CI rejects a stale
`MODULE.bazel.lock`. A merge to `main` publishes `justinswe/seerrmcp` to Docker Hub, tagged with the commit.
