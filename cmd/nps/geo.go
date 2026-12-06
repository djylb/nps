package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/djylb/nps/lib/install"
)

const geoUsage = `Usage: nps geo [command] [name...]

Manage the data files of geoip:, geosite: and asn: access-list rules.
A file that is missing turns its rules off.

Commands:
  status            show the files (the default)
  update [name...]  download the latest release of the files named, or of
                    geoip and the files already present; "all" names every file
  remove name...    delete the files named, turning their rules off at the
                    next start

Names: geoip, geosite, asn, all
`

// runGeo runs "nps geo" with args, the words after it, over files, writing
// to out, and returns the exit status. "nps update-geo" is "nps geo update".
func runGeo(out io.Writer, files []install.GeoFile, args []string) int {
	sub := "status"
	if len(args) > 0 {
		sub, args = strings.ToLower(args[0]), args[1:]
	}
	switch sub {
	case "status", "list", "ls":
		printGeoStatus(out, install.GeoStatusOf(files))
		return 0
	case "update", "up":
		return geoUpdate(out, files, args)
	case "remove", "rm":
		return geoRemove(out, files, args)
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(out, geoUsage)
		return 0
	}
	_, _ = fmt.Fprintf(out, "unknown geo command %q\n\n%s", sub, geoUsage)
	return 2
}

func geoUpdate(out io.Writer, files []install.GeoFile, names []string) int {
	picked, err := install.PickGeoFiles(files, names...)
	if err != nil {
		_, _ = fmt.Fprintln(out, err)
		return 2
	}
	_, _ = fmt.Fprintf(out, "Checking %s ...\n", geoNameList(picked))
	res := install.UpdateGeoData(picked, func(r install.GeoResult) {
		var what string
		switch r.Outcome {
		case install.GeoUpdated:
			what = "updated"
		case install.GeoUnchanged:
			what = "up to date"
		default:
			what = "failed: " + r.Err.Error()
		}
		// Each line is printed as soon as its file is done, so the columns
		// have fixed widths: names and release tags are short.
		_, _ = fmt.Fprintf(out, "  %-8s %-13s %s\n", r.File.Name, orDash(r.Version), what)
	})
	if res.Changed() {
		_, _ = fmt.Fprintln(out, "A running nps applies the new data within a minute.")
	}
	if res.Err() != nil {
		return 1
	}
	return 0
}

func geoRemove(out io.Writer, files []install.GeoFile, names []string) int {
	if len(names) == 0 {
		_, _ = fmt.Fprint(out, "name the files to remove\n\n"+geoUsage)
		return 2
	}
	picked, err := install.PickGeoFiles(files, names...)
	if err != nil {
		_, _ = fmt.Fprintln(out, err)
		return 2
	}
	status := 0
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, f := range picked {
		if err := install.RemoveGeoData(f); err != nil {
			_, _ = fmt.Fprintf(w, "  %s\tfailed: %v\n", f.Name, err)
			status = 1
			continue
		}
		_, _ = fmt.Fprintf(w, "  %s\tremoved\n", f.Name)
	}
	_ = w.Flush()
	_, _ = fmt.Fprintln(out, "Restart nps to turn the rules of removed files off.")
	return status
}

func printGeoStatus(out io.Writer, sts []install.GeoStatus) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tSTATE\tVERSION\tSIZE\tMODIFIED\tPATH")
	var missing []string
	for _, st := range sts {
		if !st.Exists {
			missing = append(missing, st.File.Name)
			_, _ = fmt.Fprintf(w, "%s\toff\t-\t-\t-\t%s\n", st.File.Name, st.File.Path)
			continue
		}
		_, _ = fmt.Fprintf(w, "%s\ton\t%s\t%s\t%s\t%s\n", st.File.Name, orDash(st.Version), humanSize(st.Size), st.ModTime.Format("2006-01-02 15:04"), st.File.Path)
	}
	_ = w.Flush()
	if len(missing) > 0 {
		_, _ = fmt.Fprintf(out, "\nRules of files that are off are skipped. Turn them on with: nps geo update %s\n", strings.Join(missing, " "))
	}
}

func geoNameList(files []install.GeoFile) string {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	return strings.Join(names, ", ")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
