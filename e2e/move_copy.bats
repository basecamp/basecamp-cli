#!/usr/bin/env bats
# move_copy.bats - Test move and copy error handling

load test_helper


@test "move without an item shows error" {
  create_credentials
  create_global_config '{"account_id": 99999}'

  run basecamp move
  assert_failure
  assert_output_contains "ID required"
}

@test "move without a destination shows error" {
  create_credentials
  create_global_config '{"account_id": 99999}'

  run basecamp move 789 --json
  assert_failure
  assert_output_contains "--to-project required"
}

@test "copy without an item shows error" {
  create_credentials
  create_global_config '{"account_id": 99999}'

  run basecamp copy
  assert_failure
  assert_output_contains "ID required"
}

@test "copy refuses two kinds of destination" {
  create_credentials
  create_global_config '{"account_id": 99999}'

  run basecamp copy 789 --to-board 1 --to-list 2
  assert_failure
  assert_output_contains "--to-board and --to-list cannot be combined"
}
