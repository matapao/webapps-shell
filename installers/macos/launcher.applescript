-- The app's executable (build.sh compiles it with osacompile): what its icon runs, and what a .webapp file or a
-- webapps: link opened with it runs, the file or the link given to the program, which is in Contents/Helpers with any
-- app it carries. "webapps-shell open" starts WebApps if it isn't running and opens it in the browser.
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
	do shell script quoted form of program & " " & args & " > /dev/null 2>&1 &"
end helper
