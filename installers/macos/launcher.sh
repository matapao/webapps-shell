#!/bin/sh
# The app's executable: what the icon runs. The program itself is in Contents/Helpers, with any app it carries.
exec "$(dirname "$0")/../Helpers/webapps-shell" @OPEN@
