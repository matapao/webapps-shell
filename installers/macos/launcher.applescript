-- The droplet sends launches, .webapp files and webapps: links to the local WebApps program.
on run
	helper("@OPEN@")
end run

on open things
	repeat with f in things
		helper("@OPEN@ " & quoted form of POSIX path of f)
	end repeat
end open

on open location address
	helper("@OPEN@ " & quoted form of address)
end open location

on helper(args)
	set program to POSIX path of (path to me) & "Contents/Helpers/webapps-shell"
	try
		do shell script quoted form of program & " " & args & " > /dev/null"
	on error message
		display alert (name of me) & " couldn't open" message why(message) as critical
	end try
end helper

-- Why the program stopped, from the line it logged: open failed err="…".
on why(message)
	set AppleScript's text item delimiters to "err="
	set parts to text items of message
	set AppleScript's text item delimiters to ""
	if (count of parts) < 2 then return message
	set what to last item of parts
	if (length of what) > 1 and what starts with "\"" and what ends with "\"" then set what to text 2 thru -2 of what
	return what
end why
