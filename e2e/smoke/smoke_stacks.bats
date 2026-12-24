#!/usr/bin/env bats
# smoke_stacks.bats - Level 1: Lifecycle of a stack (a folder on your Home)

load smoke_helper

setup_file() {
  # Each test depends on the one before it: create writes the stack id the
  # rest read, and delete must come last.
  export BATS_NO_PARALLELIZE_WITHIN_FILE=true
  ensure_token || return 1
  ensure_account || return 1
}

# The stack stays empty: filing a project would move it on the caller's Home.
@test "stacks create creates a stack" {
  run_smoke basecamp stacks create "Smoke stack $(date +%s)" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data.id'

  echo "$output" | jq -r '.data.id' > "$BATS_FILE_TMPDIR/stack_id"
}

@test "stacks list includes the stack" {
  local id_file="$BATS_FILE_TMPDIR/stack_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No stack created in prior test"

  run_smoke basecamp stacks list --json
  assert_success
  assert_json_value ".data | any(.id == $(<"$id_file"))" 'true'
}

@test "stacks show returns the stack with its projects" {
  local id_file="$BATS_FILE_TMPDIR/stack_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No stack created in prior test"

  run_smoke basecamp stacks show "$(<"$id_file")" --json
  assert_success
  assert_json_value '.data.projects | type' 'array'
}

@test "stacks update renames the stack" {
  local id_file="$BATS_FILE_TMPDIR/stack_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No stack created in prior test"
  local name="Renamed stack $(date +%s)"

  run_smoke basecamp stacks update "$(<"$id_file")" "$name" --json
  assert_success
  assert_json_value '.data.name' "$name"
}

@test "stacks delete deletes the stack" {
  local id_file="$BATS_FILE_TMPDIR/stack_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No stack created in prior test"

  run_smoke basecamp stacks delete "$(<"$id_file")" --force --json
  assert_success
  assert_json_value '.ok' 'true'
}
