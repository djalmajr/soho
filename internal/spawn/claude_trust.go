package spawn

import "strings"

func isClaudeTrustDialog(screen string) bool {
	question, yes, no := false, false, false
	for _, line := range strings.Split(screen, "\n") {
		line = strings.TrimSpace(line)
		for _, cursor := range []string{"❯", ">", "→"} {
			line = strings.TrimSpace(strings.TrimPrefix(line, cursor))
		}
		if strings.Contains(line, "Is this a project you created or one you trust?") {
			question = true
		}
		switch line {
		case "Do you trust the files in this folder?":
			question = true
		case "Yes, I trust this folder":
			yes = true
		case "No, exit":
			no = true
		}
	}
	return question || (yes && no)
}
