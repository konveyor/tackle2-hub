#!/bin/bash

host="${HOST:-localhost:8080}"
path="${1:-/etc/hosts}"
name="${2:-Test}"
description="${3:-Test bucket.}"
lifespan="24"

echo "____ CREATE ____"
response=$(curl -s -X POST ${host}/buckets \
  -H 'Content-Type:application/x-yaml' \
  -H 'Accept:application/x-yaml' \
 -d \
"
name: \"${name}\"
description: \"${description}\"
lifespan: ${lifespan}
")
echo "${response}"

id=$(echo "${response}" | sed -n 's/^id: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
if [ -z "${id}" ]; then
  echo "Failed to get bucket id from create response."
  exit 1
fi

echo "____ CREATE A FILE (bucket id=${id}) ____"
curl  -F "file=@${path}" ${host}/buckets/${id}/${path}

echo
echo "____ GET THE FILE (bucket id=${id}) ____"
curl -s -X GET ${host}/buckets/${id}/${path}
