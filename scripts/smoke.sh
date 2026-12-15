#!/usr/bin/env bash
# Walks through the whole shop on a running stack: accounts, catalog, orders and emails.
set -euo pipefail
BASE_URL=${BASE_URL:-http://localhost:8080}
MAILPIT_URL=${MAILPIT_URL:-http://localhost:8025} # set to "" to skip the email check
ADMIN_EMAIL=${ADMIN_EMAIL:-admin@goshop.local}
ADMIN_PASSWORD=${ADMIN_PASSWORD:-admin-dev-only}
API=$BASE_URL/api/v1
RUN=$(date +%s)-$RANDOM

BODY=
# call EXPECTED_STATUS METHOD PATH [TOKEN] [JSON] [curl options...] sets BODY.
call() {
  local want=$1 method=$2 path=$3 token=${4:-} json=${5:-} out
  shift $(($# < 5 ? $# : 5))
  out=$(curl -sS -w $'\n%{http_code}' -X "$method" "$API$path" \
    ${token:+-H "Authorization: Bearer $token"} ${json:+-H 'Content-Type: application/json' --data "$json"} "$@")
  BODY=${out%$'\n'*}
  if [[ ${out##*$'\n'} != "$want" ]]; then
    echo "FAIL $method $path: got ${out##*$'\n'}, want $want: $BODY" >&2
    exit 1
  fi
  echo "ok   $want $method $path"
}
# field NAME prints the first string or number with that name in BODY.
field() { grep -oE "\"$1\":(\"[^\"]*\"|[0-9]+)" <<<"$BODY" | head -1 | sed -E "s/^\"$1\"://; s/\"//g"; }
expect() { [[ $2 == "$3" ]] || { echo "FAIL $1: got '$2', want '$3'" >&2; exit 1; }; echo "ok   $1 = $3"; }

EMAIL=buyer-$RUN@example.com
call 201 POST /auth/register "" "{\"email\":\"$EMAIL\",\"password\":\"password1\",\"name\":\"Buyer\"}"
call 409 POST /auth/register "" "{\"email\":\"$EMAIL\",\"password\":\"password1\",\"name\":\"Buyer\"}"
call 400 POST /auth/register "" '{"email":"nope"}'
call 200 POST /auth/login "" "{\"email\":\"$EMAIL\",\"password\":\"password1\"}"
REFRESH=$(field refresh_token)
call 200 POST /auth/refresh "" "{\"refresh_token\":\"$REFRESH\"}"
USER=$(field access_token)
call 200 POST /auth/login "" "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASSWORD\"}"
ADMIN=$(field access_token)

call 403 POST /categories "$USER" '{"name":"x","slug":"x"}'
call 201 POST /categories "$ADMIN" "{\"name\":\"Smoke\",\"slug\":\"smoke-$RUN\"}"
CATEGORY=$(field id)
call 201 POST /products "$ADMIN" "{\"category_id\":\"$CATEGORY\",\"name\":\"Keyboard\",\"price\":1990000,\"stock\":2}"
PRODUCT=$(field id)
call 200 GET "/products?category=smoke-$RUN&min_price=1&page=1&limit=10"
expect "products found" "$(field total)" 1

ORDER_JSON="{\"items\":[{\"product_id\":\"$PRODUCT\",\"quantity\":2}]}"
call 401 POST /orders "" "$ORDER_JSON"
call 201 POST /orders "$USER" "$ORDER_JSON" -H "Idempotency-Key: $RUN"
ORDER=$(field id)
call 201 POST /orders "$USER" "$ORDER_JSON" -H "Idempotency-Key: $RUN"
expect "replayed order" "$(field id)" "$ORDER"
call 409 POST /orders "$USER" "$ORDER_JSON"
expect "reason" "$(field code)" INSUFFICIENT_STOCK

for _ in $(seq 50); do
  call 200 GET "/orders/$ORDER" "$USER" >/dev/null
  [[ $(field status) == confirmed ]] && break
  sleep 0.2
done
expect "status set by the worker" "$(field status)" confirmed
if [[ -n $MAILPIT_URL ]]; then
  for _ in $(seq 25); do
    BODY=$(curl -sS "$MAILPIT_URL/api/v1/search?query=to:$EMAIL")
    [[ $(field messages_count) == 1 ]] && break
    sleep 0.2
  done
  expect "emails received" "$(field messages_count)" 1
fi

call 200 POST "/orders/$ORDER/cancel" "$USER"
expect "status" "$(field status)" cancelled
call 200 GET "/products/$PRODUCT"
expect "stock after cancelling" "$(field stock)" 2
call 200 GET /admin/orders/export "$ADMIN"
call 204 DELETE "/products/$PRODUCT" "$ADMIN"
call 404 GET "/products/$PRODUCT"
call 204 DELETE "/categories/$CATEGORY" "$ADMIN"
echo "All checks passed."
