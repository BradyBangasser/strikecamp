# camp templates

`camp new` fetches these from the strikecamp repo (`internal/host/templates/remote.go`),
so adding a starter project needs no release, only a folder here and its key in `index.json`.

```
templates/index.json              ["ruby", ...]
templates/<key>/template.json     metadata
templates/<key>/files/<path>      each file in "files" (Go text/template: {{.Name}} is the project name)
templates/<key>/Containerfile     optional: how `camp run` builds the program, after the toolchain
```

`template.json`:

| field      | meaning |
|------------|---------|
| `label`    | menu text |
| `presets`  | allowlist presets the project needs (`camp allow` lists them) |
| `ports`    | ports the app listens on (1024-65535) |
| `packages` | `{"dnf": [...], "apt": [...], "pacman": [...]}` installed in the dev image |
| `init`     | optional one-line command (`zig init`) camp offers to run in the dev container after the first open |
| `files`    | files written into the first commit |

Data only: no setup shell (a template that needs one is built in), no `.git/` or
`.devcontainer/` files, no `FROM`/`ADD`/`--from` in the Containerfile, and size limits.
The first commit is reviewed like any other, and `init` runs only if you say yes.
A fetched template can't replace a built-in one with the same key.
