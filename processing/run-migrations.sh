#!/bin/sh
set -eu

# Application SQL and River keep independent migration histories. A failure in
# either phase fails the deployment job; both up operations can be safely retried.
/bin/sh /usr/local/bin/run-migrations
exec /app/processing-river-migrate
