#!/bin/sh
# Configures the Pocket ID instance of the demo through its API.
#
# The client is created last, so finding it means that everything else is there.
set -eu

CLIENT_ID="udash-demo"

# api METHOD PATH [BODY] prints the answer, and fails on an HTTP error.
api() {
  curl --silent --show-error --fail-with-body --max-time 30 \
    --request "$1" \
    --header "X-API-Key: ${POCKET_ID_API_KEY}" \
    --header "Content-Type: application/json" \
    ${3:+--data "$3"} \
    "${POCKET_ID_URL}/api/admin$2"
}

# create PATH BODY prints the ID of the created object.
create() {
  if ! answer="$(api POST "$1" "$2")"; then
    echo "creating $1 failed: ${answer}" >&2
    echo "start again from scratch with: docker compose down --volumes" >&2
    exit 1
  fi
  id="$(echo "${answer}" | grep -o '"id":"[^"]*"' | head -n 1 | cut -d '"' -f 4)"
  if [ -z "${id}" ]; then
    echo "creating $1 returned no ID: ${answer}" >&2
    exit 1
  fi
  echo "${id}"
}

status="$(curl --silent --show-error --max-time 30 --output /dev/null --write-out '%{http_code}' \
  --header "X-API-Key: ${POCKET_ID_API_KEY}" \
  "${POCKET_ID_URL}/api/admin/clients/${CLIENT_ID}")"
case "${status}" in
  200)
    echo "Pocket ID is already configured"
    exit 0
    ;;
  404) ;;
  *)
    echo "looking up the client ${CLIENT_ID} failed with status ${status}" >&2
    exit 1
    ;;
esac

# One user per Udash permission. The group names are the roles of the default
# Udash mapping, so Udash needs no mapping of its own.
for permission in viewer publisher admin; do
  group="$(create /user-groups "{\"name\": \"udash.${permission}\", \"friendlyName\": \"Udash ${permission}\"}")"
  create /users "{
    \"username\": \"${permission}\",
    \"firstName\": \"Demo\",
    \"lastName\": \"${permission}\",
    \"displayName\": \"Demo ${permission}\",
    \"email\": \"${permission}@example.com\",
    \"emailVerified\": true,
    \"userGroupIds\": [\"${group}\"]
  }" >/dev/null
done

# By default Pocket ID leaves the groups out of the access token, which is the only
# token Udash reads. This policy adds them, and the name shown for the user.
policy="$(create /claim-mapping-policies '{
  "name": "Udash",
  "claimMappings": [
    {"claimName": "groups", "sourceType": "user_field", "sourceValue": "groups", "scope": ["groups"], "accessToken": true, "idToken": true, "userInfo": true},
    {"claimName": "name", "sourceType": "user_field", "sourceValue": "full_name", "scope": ["profile"], "accessToken": true, "idToken": true, "userInfo": true},
    {"claimName": "preferred_username", "sourceType": "user_field", "sourceValue": "username", "scope": ["profile"], "idToken": true, "userInfo": true},
    {"claimName": "picture", "sourceType": "user_field", "sourceValue": "picture", "scope": ["profile"], "idToken": true, "userInfo": true},
    {"claimName": "email", "sourceType": "user_field", "sourceValue": "email", "scope": ["email"], "idToken": true, "userInfo": true},
    {"claimName": "email_verified", "sourceType": "user_field", "sourceValue": "email_verified", "scope": ["email"], "idToken": true, "userInfo": true}
  ]
}')"

create /clients "{
  \"id\": \"${CLIENT_ID}\",
  \"name\": \"Udash\",
  \"isPublic\": true,
  \"pkceEnabled\": true,
  \"callbackURLs\": [\"http://localhost/\"],
  \"logoutCallbackURLs\": [\"http://localhost/\"],
  \"claimMappingPolicyId\": \"${policy}\"
}" >/dev/null

echo "Pocket ID is configured"
