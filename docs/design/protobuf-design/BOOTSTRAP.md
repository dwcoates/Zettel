# POST-COMPACTION BOOTSTRAP

Load these FULLY into context before any other action — they contain the
real information; this file only names them:

1. docs/archive/overhaul/ORCHESTRATION-META.md       (process rules)
2. docs/archive/overhaul/daemon.md                   (daemon architecture)
3. docs/archive/overhaul/webapp.md                   (webapp architecture)
4. docs/design/protobuf-design/figma-to-idl-redesign.vetting.md
5. docs/design/protobuf-design/figma-to-idl-redesign.deferred.md

The CANONICAL design record is docs/design/protobuf-design/figma-to-idl-redesign.md
— authoritative but large; do not load it whole by default. Read the
per-system digests under docs/design/protobuf-design/digests/ as needed; load the
full record only for contract-change work. Also load
docs/archive/overhaul/<subsystem>.md for any other subsystem being worked
(shim, elisp, store, sidecar).

THE /create-or-update-protobufs SKILL MUST NOT BE READ OR INVOKED unless
the user gives EXPLICIT permission. If it is read, under NO circumstances
follow its instructions to read further files (its design-record and
vetting-register reload obligations): that context is already loaded by
the list above.
