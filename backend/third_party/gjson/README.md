# gjson v1.18.0 with a nesting limit

Copy of github.com/tidwall/gjson v1.18.0 (MIT, see LICENSE), used through the
`replace` line in `backend/go.mod`.

The only change: `Valid` and `ValidBytes` report JSON nested deeper than 10000
levels as invalid, like `encoding/json`. Upstream recurses without a limit, so
one request of about 8 MB of `[` ended the gateway process.

To move to a newer gjson, check whether it limits the nesting itself. If it
does, delete this directory and the `replace` line (and the `COPY` lines in the
three Dockerfiles); otherwise copy the new version and redo the change around
`maxValidDepth` in `gjson.go`.
