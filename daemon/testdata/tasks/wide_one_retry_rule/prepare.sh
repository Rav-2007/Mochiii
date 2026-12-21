#!/bin/bash
# The project is testdata/wide-base, shared by the four wide tasks; this task's
# own files (workspace/) go over it. FIXTURE names this fixture's folder.
set -euo pipefail
F=${FIXTURE:?FIXTURE must name the fixture folder}
cp -R "$F/../../wide-base/." .
cp -R "$F/workspace/." .
