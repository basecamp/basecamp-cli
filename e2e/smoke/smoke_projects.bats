#!/usr/bin/env bats
# smoke_projects.bats - Level 0: Projects and accounts (read-only)
#
# Discovery is minimal: only ensure_project for the show test.
# accounts list and projects list are tested without pre-discovery
# so regressions surface as failures, not unverifiable gaps.

load smoke_helper

setup_file() {
  ensure_token || return 1
}

@test "accounts list returns accounts" {
  run_smoke basecamp accounts list --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data[0].id'
  assert_json_not_null '.data[0].name'
}

@test "projects list returns projects" {
  run_smoke basecamp projects list --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data[0].id'
  assert_json_not_null '.data[0].name'
  assert_json_not_null '.summary'

  # Capture a project ID for the show test (within this file only)
  echo "$output" | jq -r '.data[0].id' > "$BATS_FILE_TMPDIR/project_id"
}

@test "projects recent returns recently visited projects" {
  run_smoke basecamp projects recent --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_value '.data | type' 'array'
  assert_json_not_null '.summary'
}

@test "people clients list returns the project's clients" {
  local proj_file="$BATS_FILE_TMPDIR/project_id"
  [[ -f "$proj_file" ]] || mark_unverifiable "projects list did not produce a project ID"
  local proj_id
  proj_id=$(<"$proj_file")

  run_smoke basecamp people clients list --in "$proj_id" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_value '.data | type' 'array'
}

@test "projects show returns project detail" {
  local proj_file="$BATS_FILE_TMPDIR/project_id"
  [[ -f "$proj_file" ]] || mark_unverifiable "projects list did not produce a project ID"
  local proj_id
  proj_id=$(<"$proj_file")

  run_smoke basecamp projects show "$proj_id" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data.id'
  assert_json_not_null '.data.name'
}

@test "accounts use sets default account" {
  ensure_account || return 0  # ensure_account traces unverifiable internally

  run_smoke basecamp accounts use "$QA_ACCOUNT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "projects home returns the Home layout" {
  run_smoke basecamp projects home --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data.projects'
  assert_json_not_null '.data.ordered_root_bucket_ids'
}

@test "projects directory returns the account's projects" {
  run_smoke basecamp projects directory --limit 5 --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data[0].id'
}
