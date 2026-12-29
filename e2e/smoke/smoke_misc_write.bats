#!/usr/bin/env bats
# smoke_misc_write.bats - Level 1: Schedule settings, recordings trash/restore, spotlight

load smoke_helper

setup_file() {
  ensure_token || return 1
  ensure_project || return 1
}

@test "schedule settings updates schedule settings" {
  ensure_schedule || mark_unverifiable "Cannot discover schedule"
  run_smoke basecamp schedule settings --include-due \
    --schedule "$QA_SCHEDULE" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "recordings trash trashes a recording" {
  ensure_todolist || mark_unverifiable "Cannot discover todolist for recordings trash"

  # Create a throwaway todo to trash
  local todo_out
  todo_out=$(basecamp todos create "Trash target $(date +%s)" --list "$QA_TODOLIST" -p "$QA_PROJECT" --json 2>/dev/null) || {
    mark_unverifiable "Cannot create todo for recordings trash test"
    return
  }
  local todo_id
  todo_id=$(echo "$todo_out" | jq -r '.data.id // empty')
  [[ -n "$todo_id" ]] || mark_unverifiable "No todo ID returned"

  run_smoke basecamp recordings trash "$todo_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'

  echo "$todo_id" > "$BATS_FILE_TMPDIR/trashed_recording_id"
}

@test "recordings restore restores a trashed recording" {
  local id_file="$BATS_FILE_TMPDIR/trashed_recording_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No recording trashed in prior test"
  local rec_id
  rec_id=$(<"$id_file")

  run_smoke basecamp recordings restore "$rec_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "recordings archive archives a recording" {
  ensure_todolist || return 0

  # Create a throwaway todo to archive
  local todo_out
  todo_out=$(basecamp todos create "Archive rec target $(date +%s)" --list "$QA_TODOLIST" -p "$QA_PROJECT" --json 2>/dev/null) || {
    mark_unverifiable "Cannot create todo for recordings archive test"
    return
  }
  local todo_id
  todo_id=$(echo "$todo_out" | jq -r '.data.id // empty')
  [[ -n "$todo_id" ]] || mark_unverifiable "No todo ID returned"

  run_smoke basecamp recordings archive "$todo_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "recordings visibility sets recording visibility" {
  ensure_todolist || return 0

  # Create a throwaway todo
  local todo_out
  todo_out=$(basecamp todos create "Visibility target $(date +%s)" --list "$QA_TODOLIST" -p "$QA_PROJECT" --json 2>/dev/null) || {
    mark_unverifiable "Cannot create todo for recordings visibility test"
    return
  }
  local todo_id
  todo_id=$(echo "$todo_out" | jq -r '.data.id // empty')
  [[ -n "$todo_id" ]] || mark_unverifiable "No todo ID returned"

  run_smoke basecamp recordings visibility "$todo_id" --visible -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "recordings backlinks lists what links to a recording" {
  ensure_todolist || return 0

  # A throwaway todo: nothing links to it, so the list is empty.
  local todo_out
  todo_out=$(basecamp todos create "Backlinks target $(date +%s)" --list "$QA_TODOLIST" -p "$QA_PROJECT" --json 2>/dev/null) || {
    mark_unverifiable "Cannot create todo for recordings backlinks test"
    return
  }
  local todo_id
  todo_id=$(echo "$todo_out" | jq -r '.data.id // empty')
  [[ -n "$todo_id" ]] || mark_unverifiable "No todo ID returned"

  run_smoke basecamp recordings backlinks "$todo_id" --json
  assert_success
  assert_json_value '.data | length' '0'
}

@test "spotlight and unspotlight a recording" {
  ensure_todolist || mark_unverifiable "Cannot discover todolist for spotlight"

  # A throwaway todo: unspotlight would otherwise remove a spotlight someone
  # set, and there is no read API to put it back.
  local todo_out
  todo_out=$(basecamp todos create "Spotlight target $(date +%s)" --list "$QA_TODOLIST" -p "$QA_PROJECT" --json 2>/dev/null) || {
    mark_unverifiable "Cannot create todo for spotlight test"
    return
  }
  local todo_id
  todo_id=$(echo "$todo_out" | jq -r '.data.id // empty')
  [[ -n "$todo_id" ]] || mark_unverifiable "No todo ID returned"

  run_smoke basecamp spotlight "$todo_id" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_value '.data.id' "$todo_id"

  run_smoke basecamp unspotlight "$todo_id" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_value '.data.spotlighted' 'false'

  basecamp recordings trash "$todo_id" -p "$QA_PROJECT" --json >/dev/null 2>&1 || true
}
