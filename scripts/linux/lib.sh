# Shared by inside.sh and session.sh.
result() { # name, 0|1, detail
  local line
  if [ "$2" -eq 0 ]; then line="PASS  $1"; else line="FAIL  $1  ($3)"; fi
  echo "$line"; echo "$line" >>"$LOGS/results"
}
