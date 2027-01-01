#!/usr/bin/env bats
# smoke_projects_write.bats - Level 2: Project CRUD lifecycle (serial)

load smoke_helper

setup_file() {
  ensure_token || return 1
  ensure_account || return 1
}

@test "projects create creates a project" {
  run_smoke basecamp projects create "Smoke project $(date +%s)" \
    --description "Automated smoke test project" --json
  assert_success
  assert_json_value '.ok' 'true'
  assert_json_not_null '.data.id'

  echo "$output" | jq -r '.data.id' > "$BATS_FILE_TMPDIR/created_project_id"
}

@test "projects update updates a project" {
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")

  run_smoke basecamp projects update "$proj_id" \
    --name "Smoke updated $(date +%s)" --json
  assert_success
  assert_json_value '.ok' 'true'
}

@test "projects update sets dates and color, and leaves who can join alone" {
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")

  run_smoke basecamp projects update "$proj_id" --color blue \
    --start-date 2027-02-01 --end-date 2027-03-31 --json
  assert_success
  assert_json_value '.data.start_date' '2027-02-01'
  assert_json_value '.data.end_date' '2027-03-31'
  assert_json_value '.data.all_access' 'false'
}

@test "projects update turns the timesheet on and off" {
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")

  run_smoke basecamp projects update "$proj_id" --timesheet on --json
  assert_success
  if echo "$output" | jq -e '.notice // "" | contains("ignored the timesheet setting")' >/dev/null; then
    mark_unverifiable "Account has no timesheets"
  fi
  assert_json_value '.data.timesheet_enabled' 'true'

  run_smoke basecamp projects update "$proj_id" --timesheet off --json
  assert_success
  assert_json_value '.data.timesheet_enabled' 'false'
}

@test "projects wallpaper set uploads a tiled wallpaper" {
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")
  local png="$BATS_FILE_TMPDIR/wallpaper.png"
  printf '%s' 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==' |
    base64 -d > "$png"

  run_smoke basecamp projects wallpaper set "$png" --mode tile --project "$proj_id" --json
  assert_success
  assert_json_value '.data.wallpaper.mode' 'tile'
  assert_json_not_null '.data.wallpaper.url'
  touch "$BATS_FILE_TMPDIR/wallpaper_set"
}

@test "projects logo set uploads a logo without changing wallpaper" {
  [[ -f "$BATS_FILE_TMPDIR/wallpaper_set" ]] || mark_unverifiable "No wallpaper set in prior test"
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")
  local png="$BATS_FILE_TMPDIR/logo.png"
  printf '%s' 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==' |
    base64 -d > "$png"

  run_smoke basecamp projects logo set "$png" --project "$proj_id" --json
  assert_success
  assert_json_not_null '.data.logo.url'
  assert_json_value '.data.wallpaper.mode' 'tile'
  touch "$BATS_FILE_TMPDIR/logo_set"
}

@test "projects logo remove clears only the logo" {
  [[ -f "$BATS_FILE_TMPDIR/logo_set" ]] || mark_unverifiable "No logo set in prior test"
  local proj_id
  proj_id=$(<"$BATS_FILE_TMPDIR/created_project_id")

  run_smoke basecamp projects logo remove --project "$proj_id" --json
  assert_success
  assert_json_value '.data.logo' 'null'
  assert_json_value '.data.wallpaper.mode' 'tile'
}

@test "projects wallpaper mode changes the layout" {
  [[ -f "$BATS_FILE_TMPDIR/wallpaper_set" ]] || mark_unverifiable "No wallpaper set in prior test"
  local proj_id
  proj_id=$(<"$BATS_FILE_TMPDIR/created_project_id")

  run_smoke basecamp projects wallpaper mode fill --project "$proj_id" --json
  assert_success
  assert_json_value '.data.wallpaper.mode' 'fill'
}

@test "projects wallpaper remove clears the wallpaper" {
  [[ -f "$BATS_FILE_TMPDIR/wallpaper_set" ]] || mark_unverifiable "No wallpaper set in prior test"
  local proj_id
  proj_id=$(<"$BATS_FILE_TMPDIR/created_project_id")

  run_smoke basecamp projects wallpaper remove --project "$proj_id" --json
  assert_success
  assert_json_value '.data.wallpaper' 'null'
}

@test "projects star stars the project" {
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")

  run_smoke basecamp projects star "$proj_id" --json
  if [[ "$status" -ne 0 ]] && echo "$output" | grep -q '403'; then
    mark_unverifiable "Account cannot pin projects"
  fi
  assert_success
  assert_json_value '.data.starred' 'true'

  run_smoke basecamp projects show "$proj_id" --json
  assert_success
  assert_json_value '.data.starred' 'true'
  touch "$BATS_FILE_TMPDIR/project_starred"
}

@test "projects unstar removes the star" {
  [[ -f "$BATS_FILE_TMPDIR/project_starred" ]] || mark_unverifiable "No project starred in prior test"
  local proj_id
  proj_id=$(<"$BATS_FILE_TMPDIR/created_project_id")

  run_smoke basecamp projects unstar "$proj_id" --json
  assert_success
  assert_json_value '.data.starred' 'false'

  run_smoke basecamp projects show "$proj_id" --json
  assert_success
  assert_json_value '.data.starred' 'false'
}

@test "projects delete deletes a project" {
  local id_file="$BATS_FILE_TMPDIR/created_project_id"
  [[ -f "$id_file" ]] || mark_unverifiable "No project created in prior test"
  local proj_id
  proj_id=$(<"$id_file")

  run_smoke basecamp projects delete "$proj_id" --json
  assert_success
  assert_json_value '.ok' 'true'
}
