# Reversible person merges

Person merges combine two curated profiles without treating either side as
disposable. The selected survivor keeps its person ID and vCard UID. The
absorbed person is deleted only after its bindings and profile rows have been
reconciled inside the same transaction. A split creates a new person and UID;
historical IDs and retired UIDs are never reused.

## Durable state

Each merge stores two related forms of history:

- `person_merges.snapshot_blob` is the SHA-256-verified, canonical snapshot of
  both roots and every registered row needed to interpret the merge. This is
  the canonical audit payload; normal merge and split operations do not
  rewrite it.
- `person_merge_rows` is operational undo state. Later merges and splits can
  rebase its current row locators and dispositions while preserving the
  snapshot's audited meaning.
- `person_merge_participants` records survivor and absorbed lineage. Split IDs
  close selected lineage, and `current_person_id` becomes `NULL` when a merge
  has no remaining absorbed lineage.

History lists each lineage participant's current identities, and reads saved
profile contact points, including service and scope, from the existing
snapshot. Split offers participant identities and shows them on the resulting
profiles in its receipt.

Exact reversal means the selected lineage and live dependencies still permit
the pre-merge profiles to be restored. Partial splits move only attributable
rows and report ambiguous or unrestored rows. The implementation must not call
a split exact when any required row was skipped.

## Automatic fact history

A merge moves the absorbed person's fact generations, claims, resolutions, and
decisions to the survivor, along with the evidence those claims cite and its
status events. Later sweeps can then retire a moved value when its source
message is deleted. Evidence that only a brief cites isn't moved; it is deleted
with the absorbed person.

The snapshot and undo journal record only the generations. The other rows are
left out because an immutable snapshot could keep message text after the
message is deleted. A split restores the generations first, then follows them
to return the remaining rows, including status events and decisions that sweeps
added after the merge. If a partial split doesn't restore the absorbed profile,
this history stays with the source person and the generations are reported as
ambiguous.

Some automatic values have no decision in their current person's history:

- Merges made before this history was moved deleted it. Their snapshots have
  no generations, so a split can't restore it.
- After a merge, a sweep can save a value on the survivor from a claim that a
  later split returns. The value stays, but its decision goes with the claim.

`person facts without-evidence` lists these values.

## Lifecycle boundaries

- Active merge lineage prevents deletion of the current person. A completed
  split releases that guard.
- A profile with an active CardDAV publication cannot participate in a merge.
  Merging it locally would otherwise change identity while an external address
  book still owns publication state for the old profile.
- Snapshots retain merge-time profile values after later live edits or
  redaction. Complete subset packets therefore require attributes, profiles,
  and native vCard resources together, and the subset command warns that the
  packet contains historical personal data. Subsets omit automatic fact history,
  including the generations that the merge packet names.
- There is no separate purge operation. Removing durable history would also
  remove the evidence needed to inspect or reverse the merge.

## Table-registry invariant

`personMergeTableRegistry` is the closed inventory of direct and polymorphic
references to `persons`. Merge code must classify every such reference before
the absorbed root is deleted. The inventory test reads the live SQLite and
PostgreSQL catalogs and compares every direct foreign key with the registry;
known polymorphic references are asserted explicitly.

A change that adds a person reference must update the registry and any
table-specific merge or restore semantics in the same change. Both inventory
tests must pass before that schema can ship.

## Schema-migration rule

Snapshot rows record their column names and values. Restore statements use
those recorded columns, so a migration that renames or removes one of them can
make historical packets impossible to replay. Adding a required column with no
database default can also prevent recreation of a deleted snapshot row.

Before changing a snapshotted table, the migration must choose and verify one
forward path:

1. Keep old snapshot columns and row insertion compatible with the new schema.
2. Transform stored snapshots and journal JSON once during migration, preserve
   their meaning, and recompute each snapshot hash.

The migration must exercise a merge created with the pre-migration schema and
split it after the upgrade on SQLite and PostgreSQL. Do not add a permanent
dual-read fallback for an obsolete packet shape.
