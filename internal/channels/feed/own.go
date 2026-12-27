package feed

import "strings"

// OwnAddresses are those that somebody writes from who signs in with login.
func OwnAddresses(login string) []string {
	login = strings.ToLower(strings.TrimSpace(login))
	name, host, ok := strings.Cut(login, "@")
	switch {
	case !ok || name == "" || host == "":
		return nil
	case host == "gmail.com" || host == "googlemail.com":
		return []string{name + "@gmail.com", name + "@googlemail.com"}
	}
	return []string{login}
}
