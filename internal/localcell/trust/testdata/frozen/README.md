# Fixed examples of what an old host reads

`examples.json` holds fixed examples of the records that a released service host
reads when it no longer is the activated generation's program: the installation
record, the journal of `payload` and the form of a generation's name. A released
host cannot be changed any more. These examples hold the readers in the tree
equal to its readers, so that a later release cannot change a reader and its test
together without a sign.

Do not edit this folder without a ruling (M589, part D), and never rebuild it
from the Go code. The examples were made outside Go, by a script that states the
forms a second time. The test pins the file by its SHA-256.

Each example has a `name`, whose first part says which reader it is for, and
`accepted`. Its bytes are `text`, or the text of `base` in which `old` stands
exactly once and is replaced by `new`. `rows` fills the journal up to that many
rows with copies of the base `row`, in which `N` becomes 3, 4 and so on. `pad`
appends spaces up to that many bytes. `bytes` and `sha256` are those of the result.

An installation record is read for the root `/srv/cell` and the owner `1000`.

The frozen-record test also covers `channel/receipt.json` and
`trust/trust-state.json`. A new installation-record format number needs its
reader in one release before a writer uses that number in a later release.

`TestFreezeLimits` builds the larger boundary examples and reads them from disk.
It also checks the modes, links, and required names of the installation marker,
records, folders, and locks. `TestHostDecisionNarrow` covers the old host's
decision when the layout changes. `TestInstallationOwnership` supplies foreign
ownership through a file-info seam. Changing the actual owner of each required
path needs root.
