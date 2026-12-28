Go extension for OpsDeck Blood (protocol 1). OpsDeck runs `command` from `opsdeck.json` with one JSON argument and renders the JSON printed on stdout.
Tools come from mise: `mise run test`, `mise run build`.
Every action must stay read-only, except `s3.save` (edit an existing S3 text file, conditional on its ETag); these profiles can point at production.
