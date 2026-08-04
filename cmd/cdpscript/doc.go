/*
Cdpscript runs a browser automation script.

A script is a txtar archive containing a main.cdp file, whose commands run in
order against a browser cdpscript launches or attaches to. The same archives
run as tests through the cdpscripttest package, so a script that reproduces a
bug can become the regression test for it.

Usage:

	cdpscript [options] <script.txtar>
	cdpscript [options] -

With - as the script path, cdpscript reads the archive from standard input.

A script can also run itself. Put a shebang line at the top of the archive,
above the first file marker, name the file with a .cdpscript extension, and
make it executable:

	#!/usr/bin/env cdpscript
	# greet - print the title of a page
	#
	# usage: greet.cdpscript URL

	-- main.cdp --
	goto $ARG1
	title

	$ chmod +x greet.cdpscript
	$ ./greet.cdpscript https://example.com
	Example Domain

The rest of that comment section is the script's help text, printed by
--help. Use "#!/usr/bin/env -S cdpscript -headless" to pass options.

Options:

	-v, -verbose
	    Enable verbose logging.
	-o, -output dir
	    Write screenshots, PDFs, and other artifacts here.
	-headless
	    Run a launched browser without a window.
	-timeout duration
	    Default timeout for browser startup and selector waits.
	    (default 30s)
	-tab id
	    Attach to an existing browser tab by its ID, as reported by
	    /json/list, instead of launching one.
	-port port
	    Chrome remote debugging port. (default 9222)

# Exit status

	0    success
	1    script error
	2    usage error
	3    an assert command failed
	130  interrupted by SIGINT or SIGTERM

See the cdpscript package for the command set and the script syntax, and
skills/writing-cdp-scripts/references/script-format.md for the format
reference.
*/
package main
