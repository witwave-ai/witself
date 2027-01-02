# Component-set trust v1

Status: frozen B1 wire format and offline harness contract, 2026-10-27. The
`witself` command links this package for `witself local`. The owner application
gate remains pending. [Implementation plan](implementation-plan.md) records the
remaining gates.

## Bootstrap and delivery boundary

A reviewed installer, trusted package or trusted tap is the initial trust anchor.
A compromised script fetched and executed directly can replace its own key; no
downstream signature authenticates an already-compromised script. Existing
Sigstore release evidence remains independent evidence, not replaced by this
format. Root custody and production signing require S7-F2 approval. The owner
gave the root-custody part and made the root keys on 2026-12-29 UTC. The first
root delegated the release key that signs the sets; release `v0.0.349` has the
first published set.

The following **do not exist yet**: a command that runs the LC-S7D
update/restore flow (its parts are in the code and switched off), supervisor
launch-check wiring, and a Windows MSI build. B2 bootstrap verification and B3
channel ownership/private payload handoff exist only through their explicit dark
paths. Windows production packaging remains gated by the S7-F1 follow-up.
`ProductionRoots()` returns the one production root in
`internal/localcell/trust/production_root.txt`. Its key ID is
`1d208e3ccc1c25118e645abfc59b622b87e85b095171f70e5a04f85f70ca6a22`, and a test
pins it. `install.sh`, `install.ps1` and the Homebrew helper each hold the
same key as one line, and a test compares them with that file.
Tests and rehearsals explicitly supply public fixture roots. The Go verifier
without explicit roots returns `no_trust_root`. The installers and the Homebrew
helper use their built-in root when no file is named. There is no ambient root
discovery or unsigned fallback. Checking a set uses no network. An installer can
still download the app archive that an accepted set names.

## Exact bytes and cryptography

Each document is a separate file. The signing input is every byte of that file,
including whitespace and any final newline. No canonicalization or re-encoding
occurs. SHA-256 of those exact bytes is signed using RSASSA-PKCS1-v1_5, with an RSA
modulus of exactly 3072 bits and public exponent 65537. The sole algorithm name is
`rsa3072-pkcs1v15-sha256`. A signature is exactly 384 raw bytes. Public keys are
SubjectPublicKeyInfo DER, serialized as standard padded base64. The key identifier
is lowercase hex SHA-256 of that DER, 64 characters. DER must round-trip through
SPKI encoding identically. Base64 must round-trip identically, including padding;
whitespace, URL alphabet and nonzero unused bits are refused. No algorithm agility
or negotiation exists.

The detached file `<document>.sig.json` is at most 8192 bytes and has exactly these
fields (all required): `format_version` (integer 1), `kind`, `algorithm`, and
`signatures` (array). Each signature object contains exactly `key_id` and
`signature`. Duplicate key identifiers refuse. `component_set` requires exactly
one delegated release-key signature; direct root signatures refuse. `delegation`
requires exactly one current-root signature. `root_rotation` requires exactly two
signatures, one current-root and one new-root, in either order. Any additional or
missing signature refuses.

Verification order is size bounds, envelope validation, key lookup in accepted
trust state, verification of the raw bytes, then document parsing. No unverified
metadata controls paths, extraction or trust selection. Rotation necessarily has
a two-stage authentication: select and verify the current root from trusted state
first; only then parse the authenticated new SPKI, verify its proof-of-possession
signature over the same bytes, and commit the rotation. Selecting an entirely new
key from the old state before reading a rotation would be impossible. Neither
partial verification nor a failed second signature advances state. With multiple
explicit bootstrap roots and no persisted selection, either trusted signature may
authenticate the initial parse, but the distinct old root must also authenticate
the bytes before selecting it as the chain anchor. Root-list and signature order
do not change acceptance.

## Strict JSON profile

Documents are UTF-8, one top-level object, without trailing JSON values. Invalid
UTF-8 and unpaired UTF-16 escapes refuse. Duplicate object names refuse at every
depth, including escaped equivalent spellings. Maximum container depth is eight,
counting the outer object as one. Every decoded string and object key is at most
4096 UTF-8 bytes. Integers use unsigned decimal digits, with no sign, fraction or
exponent, and must fit uint64. JSON syntax disallows NaN and Infinity. Schema
booleans must be JSON booleans. Schema arrays must be arrays, including an explicit
empty array where appropriate; null is never a substitute. All schema fields are
required except explicitly optional fields below. All known nested objects refuse
unknown fields; unknown top-level fields are ignored unless named in `critical`. Field names are
case-sensitive; case-folded aliases never overwrite understood fields.
Unknown fields still obey the universal JSON size, duplicate, string and depth
profile. `critical` is an array of distinct names of understood top-level fields;
an unknown name refuses, even if its corresponding field is absent.

All documents require `format_version: 1`, `critical`, `kind`, `issued_at` and
`expires_at`. Times use exactly `YYYY-MM-DDTHH:MM:SSZ`, valid RFC3339 UTC seconds,
with expiry strictly after issuance. Component sets are at most 262144 bytes;
delegations and rotations are at most 16384 bytes. The envelope follows the same
strict JSON profile but ignores no fields.

## Document schemas

All sequence numbers below are positive uint64 values. Release sequence is scoped
to channel; only `stable` exists in v1. An initial explicit root has sequence 1.

### Delegation

Besides common fields, `kind` is `delegation`; fields are `root_sequence`,
`delegation_sequence`, `keys` (nonempty array of `{key_id, spki}` public keys), and
`revoked_key_ids` (array of distinct key identifiers). Key identifiers in `keys`
are distinct, validated against their SPKI. A revocation may name a key no longer
in the accepted key set. Root keys cannot become release authority merely by
appearing in the delegation. The newest accepted delegation replaces the prior
release-key set and revocation list.

### Root rotation

Besides common fields, `kind` is `root_rotation`; fields are `root_sequence`,
`new_sequence`, and `new_root` (`{key_id, spki}`). `new_sequence` must equal
`root_sequence + 1`, without overflow. The new root must differ from the old root.
Persisted root history contains every root in sequence order; retired roots cannot
be delegated as release keys or selected again by rotation.
After complete authentication, persist the new root and invalidate the old
root's delegation authority. A new-root delegation is required for acquisition.

### Component set

Besides common fields, `kind` is `component_set`. Required fields:

| Field | Type and bound |
|---|---|
| `root_sequence`, `delegation_sequence`, `release_sequence` | Positive uint64 |
| `release_tag` | Exactly `vX.Y.Z`, decimal nonnegative components without leading zeros |
| `channel` | Literal `stable` |
| `source` | `{repository, commit}`; repository nonempty string; commit lowercase 40-hex |
| `provenance` | `{checksums_sha256, sigstore_bundle}` with a lowercase 64-hex checksum and safe relative bundle path. For a release these identify the exact checksum file bytes and `component-set-checksums.txt.sigstore.json`. |
| `license`, `sbom` | Safe relative paths. A release uses the distinct base names of the license and SBOM files listed in the checksum file. |
| `rollback` | `{allowed_targets}` array of distinct positive release sequences strictly below this release |
| `platforms` | One to six distinct OS/architecture entries |

Each platform has `os` (`darwin`, `linux`, `windows`), `arch` (`amd64`, `arm64`),
nonempty `min_os`, `components`, and `glibc_floor`. `glibc_floor` is required on
Linux, exactly `2.NN` with two decimal digits; it is omitted or empty elsewhere.
There is exactly one `app`, `service_host`, `server` and `postgresql`, at least one
`worker`, and at most one optional `extension`. Unknown roles refuse. Multiple
workers are distinct components with unique archive names and paths. All archive
names and inventory paths are unique across a platform. These metadata assertions
do not certify an OS minimum, redistribution license or native loader compatibility.

Every component has the following required fields:

| Field | Type and bound |
|---|---|
| `role`, `version` | Known role above; nonempty version string |
| `archive` | `{name, size, sha256, format}`; safe single basename; positive uint64 size at most 2147483648 bytes; lowercase 64-hex digest; `tar.gz` or `zip` |
| `inventory` | Nonempty array, at most 4096 entries; schema below |
| `depends_on` | Array of distinct existing roles; no self-dependency or dependency cycle |
| `required_extensions` | Array of `{name, version, abi}`; **empty in v1** |
| `schema` | `{target, accepted_min, accepted_max}` uint64 values with accepted_min ≤ target ≤ accepted_max |
| `ownership` | `{package_owned_paths, private_payload_paths}` arrays; distinct safe inventory paths partitioning the component's complete inventory |
| `postgresql` | Required only for role `postgresql`; forbidden on other roles |

`postgresql` has `major` (integer 16), `version` (equal to component version,
starting with `16.`), nonempty `distribution` and `build`, `runtime_libraries`
(array of safe relative paths), and positive uint64 `data_layout_version`.
The extension schema is reserved; an empty required-extension list expresses the
current vector path's lack of an extension dependency.

Each inventory entry has exactly `path`, `size` (uint64), `sha256` (lowercase
64-hex), `mode` (`0644` or `0755`), and `executable` (boolean, true exactly for
`0755`). Paths are relative forward-slash paths, at most 1024 bytes, NFC according
to frozen Unicode 16.0.0 canonical normalization. Empty, `.` and `..` segments,
leading slash, backslash, NUL and colon (including drive prefixes and alternate
streams) refuse. Across all components on one platform, including `app`, no
inventory file may be an ancestor directory of, or lie below, another inventory
file. Paths are unique. The inventory sum must not exceed declared archive size;
this explicit v1 constraint also rejects highly compressible otherwise-valid
archives whose uncompressed contents exceed their compressed archive length.

## State, freshness, revocation and installation binding

`TrustState` has memory and file implementations. State records the accepted root
sequence, root identity and public key, newest delegation sequence and public
keys/revocations, highest release sequence and tag per channel, authenticated
rollback policy, and committed installed document identities. Same-sequence
metadata must match the already accepted exact document; equivocation refuses.
Root sequence advances only through dual-signed rotation. Delegation sequences
never decrease. A root rotation does not reset the delegation sequence: the
first delegation accepted under a new root carries a sequence above the last
accepted one. Release acquisition rejects lower sequence replay by default.
Explicit `AllowRollback` additionally requires the target in the **current
high-water release's** allowed-target list; a candidate cannot authorize its own
downgrade. Allowed rollback does not lower security high-water marks or restore
old delegation authority. Equal release sequence cannot substitute different
bytes, tag or policy.

The caller supplies a clock `{Now, Trusted}`. A trusted clock reports `fresh` from
issuance inclusive until expiry exclusive, `not_yet_valid` before issuance, and
`expired` at or after expiry. An untrusted clock reports `unknown_clock`.
A component validity interval must be contained in its delegation interval.
Acquisition requires fresh component and accepted delegation authority, and current
root/delegation sequences and revocations. Repair has the same acquisition rule.
Trust-document acceptance also requires freshness. A current revoked key refuses
acquisition even if its old signature remains cryptographically valid.

`VerifyComponentSet` authenticates and checks without recording installation.
`AcceptForAcquisition` persists release high-water state. `AcceptSet` also binds a
complete selected platform's components to this exact verified manifest; passing
a component from another manifest refuses, even if that manifest is independently
valid. Component values must come from `ParseComponentSet` on those exact document
bytes; an internal provenance stamp prevents substituting even identical metadata
parsed from a different manifest. Callers may set expected tag and OS/architecture to require an exact target.
Only `AcceptSet` commits installation eligibility. `AcceptForOfflineStart` accepts
only the exact committed document and envelope identity already in state, without
requiring current freshness or reauthorizing a revoked signer. It reports current
freshness and does not advance acquisition state. Expected tag and platform must
also match the committed selected-platform receipt. Previously committed bytes are
not retroactively invalidated by expiry or later revocation in B1. This is a
boundary, not an implemented installer or revocation-distribution feature.

Every file-state read and transaction revalidates the private directory and
refuses a directory symlink or permission change.
The file adapter fails closed on Windows, where the standard library mode APIs
cannot prove private 0700/0600 permissions; Windows ACL-backed persistence is a
remaining integration boundary. In-memory verification remains portable. The
caller supplies a private directory for `trust-state.json` (0600). Memory
state is serialized. File state uses a fenced local transaction and atomic temp
write, file fsync and rename, followed by directory sync. A pre-rename failure
leaves old state intact. If directory sync fails after rename, a complete new state
may already be visible; the caller must reload before retrying. Concurrent writers refuse rather than lose a newer
sequence. A crash can leave a lock or temp file requiring caller recovery; there
is no guessed stale-lock takeover. State is bounded at 8 MiB and must follow the strict JSON profile. State is local
authority, not a signed export;
no same-user attacker resistance or restoration from untrusted state is promised.

## Bounded extraction and activation recheck

`ExtractVerified(ctx, archivePath, component, stagingDir)` validates the declaration
and creates a fresh private 0700 staging directory. It refuses a pre-existing
staging path. Only a regular, non-symlink archive source is accepted. First pass streams at
most declared archive size plus one byte and
requires exact length and digest. The second pass uses the authenticated archive
handle, interprets only regular files, and creates directories implicitly with
0700. Entries must match the declared safe name, size, digest and mode. Duplicate,
undeclared, missing and extra entries refuse; an undeclared executable cannot be
created. Symlinks, hard links, devices, FIFOs, explicit directory entries, tar
PAX/GNU metadata/long-link records, and nonregular ZIP entries refuse. Extraction
checks cancellation and bounds every body at declared length plus one; aggregate
writes never exceed the inventory sum. Gzip decompression and archive metadata are
also bounded, so an oversized compressed stream cannot require unbounded work.
Tar accepts regular USTAR-compatible headers and at most 10 KiB of terminal zero
padding; its decompression cap is the inventory sum plus 4096 × 1024 bytes of
header/padding overhead plus 10240 bytes. ZIP preflight bounds allocation before
using the standard reader: at most 4096 records, an 8 MiB central directory,
1024-byte names, 4096-byte extra fields, entry comments and archive comments.
Multidisk and ZIP64 encodings refuse, as do inconsistent directory boundaries.
Success applies exact supported modes. Refusal removes only the staging directory
created by this call; an already-existing caller directory is never deleted.

`RecheckInventory(dir, component)` checks the full tree for missing/extra entries,
size, digest and mode after extraction. On Unix, file reads use `O_NOFOLLOW`,
reject symlinks and compare the opened file identity with before/after rooted
Lstat observations. Nonblocking open prevents a substituted FIFO from hanging.
Archive sources also use nonblocking regular-file opens on Unix. The second pass
uses a section reader bounded by authenticated archive length, even if that file
is subsequently extended. On Windows,
`os.Lstat` mode bits and the Windows reparse attribute reject reparse entries,
including non-symlink reparse tags that Go reports as regular files. Mode bits
alone cannot prove absence of reparse points. Windows does not expose Unix
executable bits through `os.Chmod`, so executable permission equivalence is not a
native Windows proof. Post-extraction content, mode, extra-file and symlink swaps
are tested. B3 **must call RecheckInventory immediately before activation** and
must protect the private payload against replacement between recheck and execution;
B1 alone does not establish a race-free execution handoff.

## Offline tooling and fixtures

Run `go run ./tools/component-release postgresql --stage <root> --out <archive>`
on Linux amd64 to prepare a PostgreSQL component ZIP. The stage root contains
`stage.json` with the pinned version, declared target, member metadata,
materialized alias mappings and required notices, and a closed `members/`
tree of regular files. The operation validates the mapping and materialized
bytes, writes through the shared private ZIP writer, and checks the closed
archive through the trust inspector before publishing it to an absent
destination. It is silent on success and uses a fixed diagnostic on refusal.
Use this operation before `componentbundle.Rebuild` in workflows that require
a product manifest. Native build receipts and final product assembly remain
separate from this operation.

On Linux amd64, run `scripts/build-postgres16-linux.sh --out /absolute/new-directory`
as a non-root Docker user. It verifies downloads, builds PostgreSQL from source
in a network-disabled Ubuntu 22.04 container, prepares the runtime and notices,
and runs the packer. Publication follows inventory, relocation, glibc 2.35 and
database checks. Keep the build records and logs alongside the ZIP.

The source uses HTTPS and the digest published on the same PostgreSQL site.
The content also matched Ubuntu's signed source package on 2026-12-20.
The Ubuntu image digest was read from Docker Hub on 2026-12-20. When the
package list was made, apt verified Ubuntu's signature on the package index.

For the next PostgreSQL minor release, check the [current minor](https://www.postgresql.org/support/versioning/)
and update `current_minor`, `checked_on`, the source and `source_date_epoch`
in `scripts/build-postgres16-linux.json`. Use `sha256sum`, `wc -c` and
`tar --full-time -tvjf` on the verified tarball. Use the latest regular file
mtime in UTC for the epoch. Under `tools/internal/pgstage`,
update the version and digest in `source.go`, `sourceEpoch` in `pins.go`
and the matching checks in `native_inputs.go`. Update the version, minor and
epoch literals in `native_inputs_test.go`, `archive_test.go`, `component_test.go`,
`source_test.go` and `pins_test.go`. Under `tools/component-release`, update
the archive name in `main_test.go` and `set_fixture_test.go` and the version
in `set_test.go`. The libpq filename follows the major.
Check the installed names against `install.txt` and run
`find "$out/stage/witself-logical-prefix/postgresql/share/timezone" ! -type d | wc -l`
to review `timezoneCount` in `install.go`. Read the new source again before
updating `notices.json` and the approved names in `archive.go`. If notices
change, recompute each size and SHA-256 over the concatenated byte ranges.
The package leaves out `euc_tw_and_big5.so`. Its source `big5.c` is partly
copied from the program lv, which is published under the GPL, and we know of no
permission for other terms. Keep it excluded. A cell stores text as UTF-8 and
still talks to clients in both encodings; only a direct conversion between EUC_TW,
BIG5 and the Mule code is missing, and a call of it fails.
Then update the counts and both fingerprints (paths in `archive_test.go`,
paths and digests in `pins_test.go`). Under `tools/component-release`, update
`commandNotices` in `main_test.go` and the member count there and in
`set_test.go`. Run `go test ./tools/...` and repeat
the container build in a fresh directory.

For a Witself release, build `component-release` with `go build` in a clean checkout of
the release commit. Put the binary, downloads and other outputs outside that
checkout. Even one untracked file can make Go mark a program as modified.
Avoid `go run` for this step because it records no revision. The tool checks its
revision when available and requires clean builds of all four Go programs at
the requested commit with the release version in their recorded linker flags.

```text
component-release set --app F --service-host F --server F --worker F --postgresql F
    --checksums F --sbom F --license F --delegation F
    --tag vX.Y.Z --commit COMMIT --issued-at T --expires-at T
    --out DIR/component-set.json
```

Use absolute, clean paths. The command writes the unsigned Linux amd64
`component-set.json` and a separate `component-set.json.info.json` measurement
record. It derives inventories from the archives and takes the authority
sequences from the delegation. The requested interval must fit inside the
delegation interval. For `vX.Y.Z`, the release sequence is
`X × 10^12 + Y × 10^6 + Z`. Both Y and Z must be below one million and the
result must fit a positive uint64. Each schema target and both bounds equal
the highest numbered core migration embedded in the tool, as returned by
`store.SchemaVersion()`. The server checks the sync and local-runtime schemas
separately. They do not appear in this format.

`checksums_sha256` is the SHA-256 over the exact bytes of the signed
`component-set-checksums.txt`. This file lists the five archives, the SBOM of
each, the SBOM of the set and the license. Each line contains a lowercase
SHA-256 digest, two spaces, a plain file name and a line feed. Names are
unique. Exclude the set, its signature envelope and all other names beginning
with `component-set.json` to avoid a circular dependency. No verifier compares
`checksums_sha256` with the checksum file, so the release step must perform
this comparison.

Run `go run ./tools/component-manifest`. No command is a shipped release product.
`keygen --out DIR --label TEST-ONLY-<name>` writes fixture-only RSA-3072 keys;
labels without that prefix refuse. `--production` always refuses with
`production key generation is not authorized before S7-F2`. The five public
fixture keypairs are `root-a`, `root-b`, `release-1`, `release-2`, `revoked-1`, under
`internal/localcell/trust/testdata/keys/`, with TEST-ONLY names and PEM labels.
Their possession grants no production authority.

For fixtures, `component-manifest build --dist DIR --tag vX.Y.Z --sequence N --channel stable --platform
os/arch=FILE --out component-set.json` reads unsigned metadata from
`DIR/component-metadata.json` and each platform template from FILE. Templates
supply source, authority sequences, dates, compatibility and ownership fields
which the specified flags cannot infer. Archive names resolve inside DIR;
digests and inventories are recomputed using the same bounded archive scanner as
extraction. The resulting document must pass the strict component schema.
The [deterministic TEST-ONLY dist recipe](../../../internal/localcell/trust/testdata/build-vector/README.md)
supplies five tiny USTAR/gzip archives and templates that reproduce the committed
`positive-built-dist` document byte-for-byte through this command. Its exact
document and envelope participate in corpus regeneration and the OpenSSL oracle;
the older synthetic schema vectors retain their frozen bytes.

`sign --key FILE --kind KIND --in DOC --out DOC.sig.json` signs exact input bytes;
rotation accepts two key flags. `verify --root PEM [--root PEM ...] [--state DIR]
[--delegation DOC] [--rotation DOC ...] --manifest DOC [--now RFC3339 |
--untrusted-clock]` verifies the chain using adjacent `.sig.json` envelopes and
prints only an outcome: reason, freshness, key identifier and sequences, never key
material or document bytes. The key identifier is public but operator logs may
redact it. No production flags, ambient private keys, network trust or release
pipeline changes are authorized.

The vector index `testdata/vectors/index.json` names each case, kind, exact document
and envelope files, setup chain, expected reason, positive classification and
negative-signature classification. Replay verifies every case. Positive envelopes
are regenerated deterministically from committed fixture private keys and compared
byte-for-byte. The independent OpenSSL oracle executes `openssl dgst -sha256
-verify <spki.pem> -signature <raw.sig> <doc>` for every positive signature and
every negative-signature case. Missing OpenSSL fails when
`WITSELF_TEST_REQUIRE_OPENSSL=1`; otherwise it loudly reports
`NOT_RUN openssl_unavailable`. The independent test profile checker is written
against this section's rules rather than calling package parsing helpers. The
vector tests never generate an RSA key; fixture generation is explicit offline
maintenance. The ceremony tool's tests generate throwaway RSA keys in their own
temporary directory to exercise `PUBLIC KEY`-labelled acceptance.

Run `go run ./tools/trust-ceremony` to build root rotations and release-key
delegations from explicit public SPKI PEMs, assemble detached signatures, and
verify authority documents using explicit starting roots and a trusted time.
The command takes no private keys and does no signing or private-key custody.
Builders require matching `PUBLIC KEY` or `TEST-ONLY PUBLIC KEY` labels across
the supplied keys. A delegation built with `PUBLIC KEY` roots rejects release
keys whose public IDs match the committed fixtures. The tool refuses a committed
fixture key in any position of a `PUBLIC KEY`-labelled document it builds or
assembles, and on every refusal it exits with status 1 and prints one fixed,
value-free reason on standard error. The labels are supplied by
the caller and are absent from the documents. These checks deter misuse and
do not establish authority or provenance. Assembly writes an adjacent
`<document>.sig.json` envelope, and verification reads adjacent envelopes for
the target and any supplied rotations.

For `assemble --kind component_set`, pass the release signer's public PEM with
`--public-key` and the externally produced raw signature with `--signature`.
Supply the delegation document itself with `--delegation FILE`. This argument
is required for a `PUBLIC KEY` signer, optional for a `TEST-ONLY PUBLIC KEY`
signer and invalid for other document kinds. Omitting a required delegation
returns `invalid_arguments`.

For either label, assembly strictly parses a supplied delegation, checks that
it lists the signer and has not revoked it, and requires matching root and
delegation sequences. The set may start when the delegation starts and expire
when it expires. Its entire validity interval must fit inside the delegation's.
With a `PUBLIC KEY` signer, the fixture ban covers every key in the delegation.
These are operator checks. Assembly does not authenticate the delegation or
read its signature envelope. Afterwards, use the Go verifier with the production
root to authenticate the delegation and verify the signed set before release.

## Publishing a component set

Build `component-set-owner` and `trust-ceremony` together in a clean checkout
and build `component-release` at the release commit. Put all three programs
in one directory. Run the owner tool on Linux or macOS. It accepts only the
production root of its own build. Authenticate that root independently and
check the printed key ID.

1. Run `component-set-owner prepare` with the full commit from the owner's
   clone. Never take the commit from the release page. Check the local
   `origin/main` before starting. The tool does not fetch. Supply absolute
   paths to the clone, work directory, public keys, delegation and any
   rotations in order. Keep each authority envelope beside its document.
2. Run `rehearse`, copy the indicated directory to Linux amd64, run
   `sh install-check.sh` with the tag and return the result with
   `rehearse --result`. Check the tag, commit, authority and release
   sequences, key IDs, archive measurements and dates on the signing sheet.
   Where you sign, independently compare the document's size and SHA-256
   with the sheet. Sign those exact bytes with RSASSA-PKCS1-v1_5 and SHA-256.
3. Give the raw 384-byte signature to `finish --signature`. Check the upload
   list and confirm the tag and document digest with `finish --publish`.
   Repeat the Linux check with the published copy and use `finish --result`
   to confirm completion.

To start over, move the tag directory away, and only if you have neither
signed the document nor published it. After signing, keep the directory and the
raw signature. Once the document is on the release, keep the directory
even if the signature upload stopped.

After a stop, follow the repair instructions and retry. If the tool has
already accepted the signature, continue with the `finish --publish`
command it prints. It rechecks the release and skips matching uploads.
Investigate unfinished assets before removing just the interrupted upload.
Move stray files and damaged copies aside so you can recover the originals.
Use a fresh copy for each Linux check.

If `document/` is lost, run `prepare` with the original inputs. It reproduces
the document with the issue and expiry times from the verified signed copy
or, if the directory was lost after publication, from the release. Check
that you published that document before signing. If a published archive
changed, restore the original on the release or use a new release. Changing
signed bytes requires a new release.

## Closed outcome reasons

All outcomes and errors contain fixed codes, not source bytes, paths or key
material. `accepted` is the sole success reason. Parsing, crypto and trust reasons:

`no_trust_root`, `document_too_large`, `envelope_too_large`, `invalid_json`,
`duplicate_key`, `profile_violation`, `unknown_critical`, `unknown_field`,
`invalid_document`, `wrong_kind`, `wrong_algorithm`, `invalid_key`,
`invalid_encoding`, `signature_length`, `signature_count`, `signature_invalid`,
`unknown_key`, `revoked_key`, `wrong_signer`, `state_invalid`, `state_io`,
`sequence_invalid`, `replay`, `rollback_denied`, `wrong_tag`, `wrong_platform`,
`schema_invalid`, `postgresql_invalid`, `extensions_unsupported`, `roles_invalid`,
`path_invalid`, `inventory_invalid`, `mode_invalid`, `not_installed`, `mixed_set`,
`expired`, `not_yet_valid`, `unknown_clock`.

Extraction reasons:

`invalid_inventory`, `unsafe_path`, `unsupported_archive`,
`archive_size_mismatch`, `archive_digest_mismatch`, `archive_invalid`,
`archive_entry_type`, `archive_duplicate_entry`, `archive_undeclared_entry`,
`archive_missing_entry`, `entry_size_mismatch`, `entry_digest_mismatch`,
`entry_mode_mismatch`, `inventory_limit`, `staging_not_fresh`, `filesystem_error`,
`cancelled`.


## Bootstrap verifiers

LC-S7B2 adds an off-by-default bootstrap path to `install.sh` and `install.ps1`
and a dormant helper for an explicitly opted-in Homebrew formula. This updates
B1's historical statement above that installer verification was still pending;
the frozen format, Go acceptance and vector bytes remain unchanged. The verifiers
stay off by default although sets are published from release `v0.0.349` on.

Only `WS_COMPONENT_SET_DIR` selects installer verification. It names a local
bundle containing `component-set.json`, `delegation.json`, their adjacent
`.sig.json` envelopes, and at most 32 optional consecutive
`root-rotation-N.json` pairs. Numbering starts at 1 for the first transition;
the signed root sequences are checked separately.
`WS_TRUST_ROOT_PEM_FILE` names a public root file that is used instead of the
built-in root, never beside it. A file that cannot be used is a refusal. There is
no return to the built-in root. `accepted` then speaks about the named root only
and says nothing about the built-in one. An installer takes an empty value as no
name. Of a value with only spaces, PowerShell answers `no_trust_root` and Unix
takes it as a path. The Homebrew helper uses the built-in root only when the
argument is left out or `nil`, and refuses an empty one. There is no ambient root discovery or
unsigned fallback. `WS_UNTRUSTED_CLOCK=1` refuses acquisition with `unknown_clock`.
Normal acquisition uses the system UTC clock; corpus clocks are injected only
through the sourceable test interfaces.

The shell verifier is embedded in the installer and uses POSIX shell, a bounded
awk JSON parser and an already-installed OpenSSL. It never fetches a verifier.
Missing OpenSSL produces a fixed dependency message and refuses. PowerShell uses
a bounded strict JSON parser compiled locally by trusted .NET `Add-Type`, with
`RSA.ImportSubjectPublicKeyInfo` and `VerifyData`; the selected path requires
PowerShell 7 with those .NET APIs. The default Windows PowerShell 5.1 installer
path retains its existing behavior. Ruby uses standard-library JSON parsing
primitives and OpenSSL RSA verification. The Homebrew `LocalCell` template flag
adds `depends_on "openssl@3"` and the private `verify_component_set!(dir,
root_pem = nil)` helper only when true. Every current product leaves it false, and
render tests compare all three current formulae byte-for-byte with their pre-B2
template output.

All implementations bound document and envelope reads, check the fixed algorithm,
RSA modulus and exponent, canonical SPKI/base64 and signature counts, and verify
the exact file bytes before parsing document fields. Delegation, dual-signed root
rotation, freshness, revocation, schema, target selection and in-session
sequence checks share the frozen corpus. The installers select the `app` archive
from one authenticated platform and check its exact length and SHA-256 before
the existing single-binary archive preflight, extraction or candidate execution.
With `WS_COMPONENT_SET_DIR` selected, these signed values determine archive
integrity for both local and downloaded archives. Neither installer copies,
requests or reads the ordinary release's `checksums.txt` in this mode. Ordinary
installs still require that file and a matching archive entry.
Refusals are fixed codes from the closed list; metadata and key material are not
printed by the selected path.

Bootstrap scope is deliberately bounded. Its trust state lasts for one invocation;
it does not provide durable rollback protection across separate invocations or an
installed-generation receipt. Because nothing is kept between runs, an
installer that is given a set without the rotation files still accepts an
unexpired delegation signed by its built-in root, and an unexpired set signed by
the key that it delegates to, also after a rotation has replaced that root. Shell path validation accepts printable ASCII and NFC-safe Latin-1
paths; Ruby and .NET refuse characters unknown to their runtime Unicode tables
before checking NFC. These checks do not replace Go's frozen Unicode 16 inventory
validation. Full component extraction, inventory recheck, durable state and the
protected activation handoff remain B3 work. Homebrew's trusted tap and pinned
archive hash remain its first-stage extraction boundary: the dormant formula
helper is not a claim of verification before Homebrew extracts its formula
archive. Existing Sigstore evidence remains independent of component signatures.

The bash and PowerShell parity scripts and the rendered Ruby helper load every
case from the shared vector index: 78 cases, with 17 positives and 61 negatives,
including 3 negative-signature cases. No corpus case is excluded. Exact refusal
reasons are checked except explicitly enumerated bootstrap diagnostic differences
in the suites; success/refusal classification must always match. One frozen
compatibility detail takes precedence over the earlier general numeric prose:
`positive-uppercase-aliases-ignored` contains a fractional value within an ignored
unknown top-level alias. B1's Go verifier accepts it. Bootstrap parsers likewise
preserve JSON numbers in ignored fields and enforce unsigned uint64 values in
understood integer fields. This does not broaden any understood schema field.

`TestBootstrapVerifierParity` runs the bash/OpenSSL and PowerShell suites where
the interpreters exist, plus the portable Windows installer verifier assertions
through `-BootstrapOnly` under PowerShell 7. Missing interpreters are reported as
`NOT_RUN <interpreter>_unavailable`; `WITSELF_TEST_REQUIRE_BOOTSTRAP_PARITY=1`
makes missing prerequisites fail. CI sets this requirement on existing native
Linux, macOS and Windows rows, and on the non-store Go lane. Native execution and
owner gating remain separate from local hermetic evidence. The remote-only
installer mocks reject service-manager calls and cell/server/worker/PostgreSQL
URLs, while Go checks keep client archive declarations limited to their matching
client binaries and declared client assets. Neither release configuration nor
publication is changed by B2.

## Channel ownership and payload handoff

LC-S7B3 adds harness-only ownership receipts, private generations and lifecycle
handoff records. When it landed, no shipped command imported this package. No
adapter executes a package manager, and no service is registered or launched by
these operations.
The frozen format and vectors above are unchanged. Historical references above
to B3 work describe the B1/B2 boundary; the following contract records what B3
implements and what still requires LC-S7D integration.

LC-S7D1A lands private update-record, journal and maintenance-fence foundations
only. No enforcement site is wired, and there is no public update or repair
path into these helpers. No shipped command starts or resumes an update. No
supported operation clears a maintenance fence; manual deletion is not safe
recovery. A future enforcement unit must establish legacy-path parity and a
supported recovery contract before using the fence. No helper creates immutable
update intent: the legacy manifest cannot authenticate a component-set identity.
Retained record mutations require an existing private intent with exact immutable
metadata matching the local installation.
Manifest generation fields are deferred to the enforcement unit. The shipped
reader refuses manifests carrying `active_generation` or `maintenance_generation`.

`ChannelAdapter.PreflightUpdate` is not connected to update execution: importing
trust from localcell would violate the shipped server/worker dependency boundary.
Authenticated installation/channel identity, safe staged-generation discard and
migration lock/process observation remain prerequisites, alongside channel
preflight, staging and activation. D2 owns recovery points and restore.

`channel receipt|inspect|preflight` and
`payload stage|activate|retire|discard|inspect` require an explicit `--root`,
`--component-set-dir` and `--trust-root-pem`. The supplied PEM must be a public
TEST-ONLY root. Target selection is explicit through `--os` and `--arch`
(defaulting to the harness platform); existing generations use `--generation`.
`payload discard` also requires `--claim-generation` and `--claim-revision`, the
generation that the pending activation would replace and that generation's
activation revision. A production invocation has no trust root and refuses with
`no_trust_root`. These paths consume local bundles and never fetch metadata or a
verifier. Harness observations emit reason codes and counts rather than private
paths, installing identities, manifests or full digests.

`<root>/channel/receipt.json` is a bounded 0600 caller declaration. It records
the channel, at most 64 cleaned absolute owned paths of at most 1024 bytes each,
installing uid or SID, caller timestamp, revision, and known component-set
identity. Writing rejects symlink components; ownership is never inferred from
PATH, Cellar or directory names. Reads revalidate private storage. A missing
receipt means unmanaged. Shell and Homebrew adapters observe each declared path
as present, absent or foreign, including identity changes and symlink swaps.
An owned path overlapping the declared data root, PGDATA or payload directory
refuses with `ownership_overlap`. A candidate affecting package-owned paths
returns `channel_action_required`; only declared lifecycle paths are allowed.
The registered Linux-package and MSI adapters return `channel_not_implemented`.

The harness root is an explicit private installation workspace. The existing
LC-S7A layout places PGDATA at `<root>/pg`; payload generations occupy the
distinct `<root>/payload` sibling, outside PGDATA. Channel preflight receives an
explicit data-root and PGDATA declaration; the harness defaults them to the
installation root and `<root>/pg`. `StageGeneration` requires an exact
`AcceptSet`-committed platform and fresh acquisition verification. Components
from a different signed manifest refuse even when independently valid. Every
archive passes `ExtractVerified` into a newly created component subtree, then
`RecheckInventory`. Generation names are the signed channel, sequence and first
16 digest characters. Existing generations are never replaced. Four generations
and a default two-GiB sum of authenticated inventories are the limits; both are
checked before extraction. Retirement is explicit.

`generation.json` retains the exact signed document and envelope, selected
components and relative host, inventory digest and byte total, staging time,
public roots and the committed trust snapshot. Reads derive the layout again
from the exact committed document. Current acquisition authority is persisted
separately at `<root>/trust/trust-state.json`; the generation snapshot cannot
silently lower current authority. The generation container changes from 0700 to
0500 after staging. Signed file modes remain unchanged so inventory recheck
still verifies their exact modes. This is owner-private storage and accidental
write protection, not protection from the same user changing permissions. A
failed extraction removes only its own new directory. If a journal write may
already have committed, the complete recorded generation is retained for reload.

`<root>/payload/handoff.json` is a separate lifecycle journal. Its form on disk
is version 2; a version 1 journal answers `installation_outdated`. Every
operation that opens the installation for writing first compares each journal row
with the live trust state, before it writes anything. The one exception is the
read of the activated generation, which removal and the service host use. If the
state no longer holds the installed record that a row was staged with, or its
root or delegation sequence is below that record's, an older trust state has
replaced a newer one. The operation then answers `installation_regressed`; the
installation must be removed and installed again. Trust that advanced without a
staged generation leaves no row, so its loss is not noticed. Receipt and
journal transactions use exclusive writer fences, private temporary files,
file fsync, rename and directory sync; concurrent or interrupted fences refuse
without guessed stale-lock takeover. Package success is never written as cell
success. The lifecycle progression is `staged` → `activating` intent →
`activated` → `superseded` → `retired`, with `faulted` reached only from
`activating`, by a discard. A previous active generation is superseded and
retained, never automatically retired.

An interrupted activation stays `activating`. The next staging, activation,
inspection or retirement settles it before its own work: it verifies the pending
generation again and completes the activation if the generation passes. If not,
the journal stays as it is and the operation ends. Its answer names the way out,
not what the verification found:

| Answer | Case | Way out |
|---|---|---|
| `activation_pending_retry` | The activation would replace another generation, and the cause can pass: a file that could not be read, an untrusted clock, a release outside its validity period or a declared package path that covers the payload. | Repeat the operation. If it keeps failing, discard the activation. |
| `activation_pending_discard` | The activation would replace another generation, and the cause is any other, such as a changed file. | Discard the activation. |
| `activation_pending_reinstall` | The activation is the first one, whatever the cause. | Remove the installation and install again. |

Staging and retirement therefore also refuse while the activation of a
generation that they do not concern stays pending. They check the declared
package paths themselves first, and then answer `ownership_overlap`. A row that
is bound to an update, or whose claim does not name the activated generation and
its activation revision, is not verified and answers
`handoff_transition_invalid`. Staging settles before it saves the trust of the
new release, so a staging that is refused here changes neither the trust nor the
journal and adds no generation. A staging that completes a pending activation
and then fails for a reason of its own leaves that activation completed.

The verification also reads what the generations share, such as the package
receipt. If the start or a staging still refuses after a discard, the damage was
not in the discarded generation, and the installation must be removed and
installed again. The leftovers described below stop only a staging.

`DiscardPendingActivation` gives up a pending activation on request; nothing
calls it automatically. The caller names the pending generation and the exact
generation and activation revision that it would replace. The generation is not
verified again, so one that no longer passes can be discarded. The only write is
the journal, where the pending row becomes `faulted`; the previous generation
stays activated. The discarded generation keeps its directory, which counts
against the limits, and its name stays taken. Staging reads the
`generation.json` of every directory under `payload/`, so a discarded generation
whose record is damaged makes every later staging answer `state_invalid`, and the
installation must then be removed and installed again. A discard that is killed
before it replaces the journal leaves a `.handoff-tmp-*` file in `payload/`, as
any killed journal write does; the discard can be repeated, but every staging
answers `generation_invalid` while that file is there. Without a pending
activation the answer is `nothing_to_discard`; a wrong name or claim, or a row
bound to an update, answers `handoff_transition_invalid`. A first activation
replaces nothing and is never discarded: it answers
`activation_pending_reinstall`, and the installation must be removed and
installed again.

The root holds one more name, the entry: the symbolic link
`witself-service-host` directly below it. Its text is `payload/`, the activated
generation and the path of its service-host member. The installation writes it
before the first activation. The entry selects nothing: the journal alone says
which generation is activated. `Republish` restores an entry that is missing or
names anything else, in one writer session, through the temporary name
`.witself-service-host.next`. The caller gives the ID of the installation that it
means. The session first checks the root's structure and takes its fences, so a
root whose fences are held answers `installation_busy`, whichever installation it
holds. After that a root that holds another installation answers
`installation_invalid` before its journal, its trust records or its entry are
judged. The result says whether the entry was right or was written, whether a
write may have happened, and which name refused. Only a link of the same user is
ever replaced; anything else found at the entry's name, or at the temporary name
when the entry has to be written, answers `entry_invalid` with that name. If
something is in the way at `service/binding.json` as well as at the temporary
name, the answer names `binding.json`, as described below. While an activation
is pending, or without an activated generation, the answer is
`handoff_transition_invalid`. Nothing calls `Republish` automatically: its only
caller is `witself local repair`, before it looks for a fault. Removal deletes
the entry first.

In every run that gets as far as the entry and is not refused there, `Republish`
also compares the record `service/binding.json` with the activated generation.
The record is one JSON object with four members: `version` (1), `generation`,
`activation_revision` (that generation's own, from the journal) and
`record_revision` (the record's own). The journal selects the activated
generation.

When removal has to stop programs of a cell that has a service record but no
host, it checks the binding. When the installation's structure is valid and its
journal is settled, removal checks the binding against the activated generation
and the one it directly replaced. A match at the named generation's activation
revision selects the activated generation's programs. Otherwise a usable binding
selects the generation it names. If the chosen generation cannot be verified,
removal has no programs to stop PostgreSQL. To stop programs from an
interrupted installation without a service record, removal looks up the
activated generation directly.

For `Republish`, a record that names the activated generation and its activation
revision is right. One that names another pair gets the activated generation's
pair and the next `record_revision`, whatever it named before. One that is
missing or damaged, or that names another pair and has the greatest
`record_revision`, is written new with `record_revision` 1, but only if
`service/descriptor.json` has the adapter `systemd-user` and names the root's
entry as its host. The first preparation by `start` or `register` writes the
binding or finds it already written, then writes the descriptor that names the
entry. Later starts leave the binding as it is. `Republish` never creates the
folder `service`.

`Republish` looks at the record twice. The first look stands before the entry is
changed and only refuses. If what stands at the name is not a regular file of
this user with mode 0600, the answer is `service_binding_invalid` with the name
`binding.json`. If the record, or a descriptor that it depends on, cannot be
read, or the folder `service` does not have mode 0700, the answer is `state_io`.
Either way a missing entry is not restored in that run. The second look stands
after the entry is right and decides. A write that fails after it began answers
`service_binding_write_failed`: the record is then the old one or the new one,
and the next run settles it. When only the record refused, the result still says
what is known of the entry, except when the first look finds a name in the way:
the result then has only that name. Removal deletes the record with the folder
`service`. A run that is killed during the write, or whose folder or root
changes during it, can leave a file `.handoff-tmp-*` in `service`, which every
reader ignores and nothing sweeps.

Retirement refuses an activated generation, a generation named by the private
service descriptor, binding or entry, or a process running either the host
file currently at the recorded path or the file with the recorded device and
inode numbers. An unreadable or invalid binding or entry also prevents
retirement. Retirement checks the generation, host path, arguments, file size
and SHA-256 against the saved record. `witself local repair`
writes a damaged binding again when the `systemd-user` descriptor names the
installation's entry. The first preparation writes the binding or finds it
already written before publishing the descriptor.
For a descriptor that names a generation's host, the damaged binding stays
until removal.
B3 native process-reference observation is Linux-only; unsupported hosts refuse retirement; their native process fixture is NOT RUN.
Linux observes executable device/inode identities through `/proc`. Missing or
denied process visibility refuses retirement; macOS has no standard-library
enumerator here and reports `process_observation_unavailable`. Windows private
receipt, trust and journal persistence fails closed until an ACL-backed adapter
exists. Windows file-index/reparse checks compile, but native Windows persistence
and read-only marking are not certified by this slice.

`Activate` is the sole generation producer for the `ServicePayload` shape. A
first activation requires fresh acquisition acceptance; an already activated
committed generation can restart offline after metadata expires. It rechecks
the whole generation, opens the absolute host with `O_NOFOLLOW|O_CLOEXEC` on
Unix, compares the host to its signed inventory, and records device/inode, size
and digest in the private activation receipt before returning the payload. It
does not resolve PATH. The harness's `payload activate --launch-check` calls
`VerifyPayloadIdentity` to reopen the host and reject a changed identity,
observed content change or symlink substitution. `Activate` reopens and checks
the host, closes its handle, and returns a pathname. It does not execute the
host. The first preparation writes a service record naming the installation's
entry and a placeholder generation. `binding.json`
names the activated generation once its publication has succeeded; until then
the activation journal decides.

A start compares less. It checks the host's path, its generation, its size and
its SHA-256 against the activation receipt and the signed inventory, and no
longer the stored device and inode numbers: a restart of the computer or a
restore can change those. Within one full check both readings of the host file
must agree in all four values. On Linux a host that starts itself first reads
the program that it was loaded from, through the kernel's link `/proc/self/exe`.
If it cannot read that program, a disk error included, it refuses with
`payload_identity_changed`. Then it reads the journal of `payload`. While an
activation is pending, or when no generation is activated, every program that
got this far refuses with `handoff_transition_invalid`. Otherwise only the
activated generation's own program goes on to the full check, and its size and
SHA-256 have to agree with that check too. The program of the generation that
the activated one replaced checks the activated host file against its receipt,
reads the installation's structure and the journal again and hands the start
over once. The activated row has to name that generation as its predecessor at
the same revision, its row has to be superseded or retired, and its own receipt
has to record no arguments and to match the program's path, size and SHA-256.
The handover uses the receipt's path and keeps the original argument vector.
If the activated host file does not match, or the system refuses to load it,
the earlier program refuses with `handover_failed`. A program that was handed
a start and is still not the activated one refuses with `handover_repeated`.
The new program takes the lifetime lock itself and makes its own full check.
All other programs at this decision refuse with `payload_identity_changed`.
The activated host checks the entry even when started by its own path. It
reads the link text twice, checks that the link belongs to the installation's
owner, and requires the exact relative path of its own program or of the
previous program recorded for the activation it directly replaced. It never
follows the link to make that check. When the link target is gone, starting
through the link itself fails before the host can run. The binding can name
either exact activation. Starting leaves the entry and binding as they were.
While the cell is stopped, `witself local repair` can bring both up to date.

Registration reads the entry's kind and exact text along with the activation
and binding before and after asking the live host. It retries a change between
the readings. For equal readings, it checks the entry against the active and
directly replaced host receipts by the same rule as the running host.

`VerifyPayloadIdentity` proves at check time that it refuses a host file whose
identity differs from the receipt's, and a symlink.
A start accepts a replacement with identical bytes at the same path when the
rest of its startup checks pass.
Execution-time atomicity is deferred to the LC-S7D supervisor. A check followed
by a separate pathname-based execution cannot atomically prevent a later
replacement. Same-user in-place rewriting also
remains the documented boundary. The LC-S7A supervisor is unchanged; LC-S7D must
wire the check and define its execution protection before claiming a race-free
runtime handoff. This slice introduces no installer, release pipeline,
publication, production root, update/restore flow or MSI build.
