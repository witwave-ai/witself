# Vectors for the staging anchor's commitment to an installed record

`vectors.json` holds test vectors for the value that a journal row's
`staging_anchor.installed` member carries: a commitment to the installed record
that was observed when the component set was staged.

The vectors were computed outside Go, by an independent program, before the Go
function existed. Tests compare the Go function with them. Do not regenerate
this file from the Go code. A change to the encoding needs a new domain version
and new vectors.

## The encoding (format 1)

```
pre-image  = S(domain)
           + S(envelope_digest) + S(key_id)
           + N(root_sequence) + N(delegation_sequence) + N(release_sequence)
           + S(release_tag) + S(os) + S(arch) + S(issued_at) + S(expires_at)
S(x)       = the count of x's bytes as 8 bytes, big-endian, then those bytes
N(n)       = n as 8 bytes, big-endian
commitment = SHA-256 of the pre-image, as 64 lowercase hexadecimal characters
domain     = "witself.localcell.staging_anchor.installed.v1"
```

The ten members are the members of the installed record in their declared
order. Strings are taken byte for byte, with no normalization.

## The file

Each vector has a `name`, the `record` (keys are the record's JSON names), the
pre-image as hexadecimal (`preimage_hex`) and the `commitment`. One case can be
checked with common tools; for the case `all-empty-and-zero` the pre-image is
the domain's length and bytes followed by eighty zero bytes:

```
{ printf '\0\0\0\0\0\0\0\055'; printf '%s' 'witself.localcell.staging_anchor.installed.v1'; head -c 80 /dev/zero; } | shasum -a 256
```
