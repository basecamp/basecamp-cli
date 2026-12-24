#!/usr/bin/env bats
# smoke_messages_write.bats - Level 1: Message CRUD operations

load smoke_helper

setup_file() {
  ensure_token || return 1
  ensure_project || return 1
  ensure_messageboard || return 1
}

@test "message create creates a message" {
  run_smoke basecamp messages create "Smoke test $(date +%s)" \
    "Automated smoke test" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data.id'

  echo "$output" | jq -r '.data.id' > "$BATS_FILE_TMPDIR/message_id"
}

@test "messages publish publishes a draft message" {
  run_smoke basecamp messages create "Smoke draft $(date +%s)" \
    "Draft body" --draft -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data.id'
  local draft_id
  draft_id=$(echo "$output" | jq -r '.data.id')

  run_smoke basecamp messages publish "$draft_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'

  # Clean up: trash the published message
  run_smoke basecamp messages trash "$draft_id" -p "$QA_PROJECT" --json
  assert_success
}

@test "messages update updates a message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages show "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_not_null '.data.content_version'
  local version
  version=$(echo "$output" | jq -r '.data.content_version')

  run_smoke basecamp messages update "$msg_id" \
    --title "Smoke updated $(date +%s)" --content-version "$version" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "messages publish publishes a message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages publish "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "messages copy copies a message onto its own board" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages copy "$msg_id" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_value '.data.source_id' "$msg_id"
  assert_json_not_null '.data.id'

  run_smoke basecamp messages trash "$(echo "$output" | jq -r '.data.id')" -p "$QA_PROJECT" --json
  assert_success
}

@test "copy copies an item without its type" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp copy "$msg_id" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_value '.data.source_id' "$msg_id"
  assert_json_not_null '.data.id'

  run_smoke basecamp messages trash "$(echo "$output" | jq -r '.data.id')" -p "$QA_PROJECT" --json
  assert_success
}

@test "move refuses the place the item is already in" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp move "$msg_id" --to-board "$QA_MESSAGEBOARD" --json
  assert_failure
  assert_json_value '.ok' 'false'
  assert_output_contains "already in"
}

@test "messages move refuses the board the message is already on" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  # A move across projects would take the QA message away, so this only
  # checks the refusal; the cross-project move is covered against local bc3.
  run_smoke basecamp messages move "$msg_id" --to-board "$QA_MESSAGEBOARD" --json
  assert_failure
  assert_json_value '.ok' 'false'
}

@test "messages pin pins a message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages pin "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "messages unpin unpins a message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages unpin "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "messages archive archives a message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages archive "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "messages restore restores an archived message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages restore "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "messages trash trashes a message" {
  local id_file="$BATS_FILE_TMPDIR/message_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No message created in prior test"
  local msg_id
  msg_id=$(<"$id_file")

  run_smoke basecamp messages trash "$msg_id" -p "$QA_PROJECT" --json
  assert_success
  assert_json_value '.ok' 'true'
}
