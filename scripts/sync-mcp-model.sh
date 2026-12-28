#!/bin/sh
# Sync the vendored basecamp-sdk model snapshot that MCP catalog generation reads.
#
# The catalog derives from basecamp-sdk's behavior model (per-operation traits:
# readonly, idempotent, pagination, retry) joined with its exported OpenAPI
# spec (operationId, method, path, tags, docs, parameter schemas). Both files
# are build products of basecamp-sdk's Smithy model, so we vendor a snapshot
# here rather than parse Smithy ourselves: CI stays hermetic and the reviewed
# diff shows exactly which surface changed when the SDK moves. Keep the
# snapshot in lockstep with the basecamp-sdk version pinned in go.mod —
# TestCatalogModelProvenance enforces it.
#
# Tag patch: the toolkit catalog joins operations to domains by tag (exactly
# one per operation, refused otherwise), and the SDK export used to leave a
# handful of operations untagged. It no longer does, so PATCHED_TAGS is empty
# and the only divergences from the upstream export are EXCLUDED_OPERATIONS
# and POLICY_EXCLUDED_OPERATIONS.
# The table stays as a seam: an operation that grew an upstream tag is a
# sync-time conflict rather than a silent double-tag, and an operation that
# arrives untagged stops the sync rather than failing later at Load.
#
# Exclusions: raw-binary upload operations (multipart/octet-stream bodies)
# can't ride the JSON tool-call convention, and the toolkit refuses non-JSON
# bodies at load, so they are dropped from both model files here. Uploads
# stay a CLI affair (basecamp attach / upload).
#
# CreateStreamTicket is excluded for the opposite reason (POLICY_EXCLUDED_
# OPERATIONS, which is not held to the "still not JSON" check): it rides the
# convention fine, but its result is a replayable bearer and a URL that embeds
# it, and the dispatcher returns a result verbatim into a model transcript
# with no reveal opt-in. Nothing on this surface could use the ticket anyway —
# opening the stream needs a WebSocket, which a JSON tool call is not — so the
# mint stays a CLI affair (basecamp events ticket --show-secret).
#
# CreateDirectUpload is excluded by policy too: it stages an attachment whose
# bytes only UploadDirectUpload can send, which is excluded above, and it
# answers with the upload's URL and headers. Uploads stay a CLI affair.
# GetNavigationAssignments and GetNavigationPings are the SDK's Internal
# operations, for Basecamp's own apps: no stability promise, and a 404 for
# any other client. The surface serves the stable reads of the same things.
# CreateDevice, GetDevice, UpdateDevice and DeleteDevice are Internal too.
# They register a phone or tablet for push with the token APNs or FCM issued
# to the app on it, which nothing calling this surface holds, and all but the
# delete answer with that token.
# CreateReply is Internal as well: the reply Basecamp's apps send from a push
# notification, with no stability promise. The surface's comment and chat
# writes make the same things through stable operations.
# GetTimeZoneSuggestion is Internal too: the zone Basecamp's apps offer when a
# device's clock disagrees with the person's, in their own alert.
# ListMyAssigningsByProject, ListMyAssignmentsByProject and
# ListMyOverdueAssignings page by an opaque cursor that only their Link
# header's URL carries. The surface's page parameter is a number and the
# dispatcher reads only a numeric page back into next_page, so a caller could
# never reach their second page. The model marks them "link" like the numbered
# listings, so nothing here can tell them apart; they stay CLI affairs
# (basecamp assignments by-project, assignments given --overdue) until it can.
#
# Usage: scripts/sync-mcp-model.sh [path-to-basecamp-sdk-checkout]
set -eu

sdk="${1:-../basecamp-sdk}"
dest="$(dirname "$0")/../internal/mcpserver/model"

# Resolve provenance before touching the destination, so a checkout that is
# not a git repo (or otherwise broken) can't leave a torn snapshot behind.
# --dirty marks a checkout with uncommitted changes, so modified model files
# are never recorded as a clean release tag.
commit=$(git -C "$sdk" rev-parse HEAD)
ref=$(git -C "$sdk" describe --tags --always --dirty)

for f in behavior-model.json openapi.json; do
  [ -f "$sdk/$f" ] || { echo "missing $sdk/$f (pass a basecamp-sdk checkout path)" >&2; exit 1; }
done

# Copy both model files, assigning tags to the operations the export leaves
# untagged and dropping the raw-binary upload operations. Refuses an
# operation that grew an upstream tag (drop it from the table then) and
# refuses any untagged operation the table doesn't cover, so the patches can
# only shrink as upstream catches up.
python3 - "$sdk" "$dest" <<'PY'
import json, sys

EXCLUDED_OPERATIONS = {
    "CreateAttachment",
    "CreateCampfireUpload",
    "UpdateAccountLogo",
    "UpdateProjectWallpaper",
    "UpdateProjectLogo",
    "UpdateMyAvatar",
    "UploadDirectUpload",
}

# Excluded by policy rather than by body shape, so these are not held to the
# "still not JSON" check above: they would ride the convention, we decline to
# serve them.
POLICY_EXCLUDED_OPERATIONS = {
    "CreateStreamTicket",
    "CreateDirectUpload",
    "GetNavigationAssignments",
    "GetNavigationPings",
    "CreateDevice",
    "GetDevice",
    "UpdateDevice",
    "DeleteDevice",
    "CreateReply",
    "GetTimeZoneSuggestion",
    "ListMyAssigningsByProject",
    "ListMyAssignmentsByProject",
    "ListMyOverdueAssignings",
}

# Query parameters dropped by policy. bc3's progress report reads
# project_ids[] and people_ids[], but a list naming no ID the caller can see
# clears the caller's saved web activity filter, so a GET that carries one can
# change state. The catalog marks the operation read-only, so neither list is
# served. `filter` is: bc3 applies it to that request and saves nothing.
POLICY_EXCLUDED_PARAMETERS: dict[str, set[str]] = {
    "GetProgressReport": {"project_ids[]", "people_ids[]"},
}

PATCHED_TAGS: dict[str, str] = {
    # Empty: basecamp-sdk now tags every exported operation itself
    # (basecamp-sdk#878). Kept as a seam, because the export has left
    # operations untagged before and the catalog join refuses them.
}

sdk, dest = sys.argv[1], sys.argv[2]
with open(f"{sdk}/openapi.json") as f:
    doc = json.load(f)

patched = []
excluded = []
dropped = []
for path in list(doc["paths"]):
    methods = doc["paths"][path]
    for method in list(methods):
        op = methods[method]
        if not isinstance(op, dict) or "operationId" not in op:
            continue
        oid = op["operationId"]
        if oid in EXCLUDED_OPERATIONS:
            body = op.get("requestBody", {}).get("content", {})
            if "application/json" in body or not body:
                sys.exit(f"{oid} takes a JSON body now — drop it from EXCLUDED_OPERATIONS")
            del methods[method]
            excluded.append(oid)
            continue
        if oid in POLICY_EXCLUDED_OPERATIONS:
            del methods[method]
            excluded.append(oid)
            continue
        if oid in POLICY_EXCLUDED_PARAMETERS:
            drop = POLICY_EXCLUDED_PARAMETERS[oid]
            names = {p.get("name") for p in op.get("parameters", [])}
            if not drop <= names:
                sys.exit(f"{oid} no longer takes {sorted(drop - names)} — drop them from POLICY_EXCLUDED_PARAMETERS")
            op["parameters"] = [p for p in op["parameters"] if p.get("name") not in drop]
            dropped.append(oid)
        tags = op.get("tags") or []
        if oid in PATCHED_TAGS:
            if tags:
                sys.exit(f"{oid} is tagged {tags} upstream now — drop it from PATCHED_TAGS")
            op["tags"] = [PATCHED_TAGS[oid]]
            patched.append(oid)
        elif not tags:
            sys.exit(f"{oid} is untagged and not in PATCHED_TAGS — assign it a domain tag")
    if not methods:
        del doc["paths"][path]

missing = sorted(set(PATCHED_TAGS) - set(patched))
if missing:
    sys.exit(f"PATCHED_TAGS entries not found in the export: {missing}")
missing = sorted(set(POLICY_EXCLUDED_PARAMETERS) - set(dropped))
if missing:
    sys.exit(f"POLICY_EXCLUDED_PARAMETERS operations not found in the export: {missing}")
missing = sorted((EXCLUDED_OPERATIONS | POLICY_EXCLUDED_OPERATIONS) - set(excluded))
if missing:
    sys.exit(f"excluded operations not found in the export: {missing}")

with open(f"{dest}/openapi.json", "w") as f:
    json.dump(doc, f, indent=2)
    f.write("\n")

# The catalog join is strict both ways, so the excluded operations leave the
# behavior model too.
with open(f"{sdk}/behavior-model.json") as f:
    bm = json.load(f)
for oid in EXCLUDED_OPERATIONS | POLICY_EXCLUDED_OPERATIONS:
    bm["operations"].pop(oid, None)
with open(f"{dest}/behavior-model.json", "w") as f:
    json.dump(bm, f, indent=2)
    f.write("\n")

print(f"patched tags onto {len(patched)} untagged operations; excluded {len(excluded)} operations")
PY

cat > "$dest/PROVENANCE.json" <<JSON
{
  "source": "github.com/basecamp/basecamp-sdk",
  "commit": "$commit",
  "ref": "$ref",
  "files": ["behavior-model.json", "openapi.json"],
  "synced_by": "scripts/sync-mcp-model.sh",
  "patches": "binary-upload operations dropped because the toolkit refuses their non-JSON bodies (EXCLUDED_OPERATIONS) and, by policy (POLICY_EXCLUDED_OPERATIONS), the stream-ticket mint, the direct-upload staging call, the two Internal navigation reads, the four Internal push-device operations, the Internal notification reply, the Internal time zone suggestion and the three listings paged by an opaque cursor; the progress report's project and people lists dropped by policy (POLICY_EXCLUDED_PARAMETERS); no tag patches applied (PATCHED_TAGS is empty — the export tags every operation) — see the sync script"
}
JSON

echo "synced model from basecamp-sdk @ $ref ($commit)"
