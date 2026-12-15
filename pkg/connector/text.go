package connector

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// TeamSpeak schickt Text mit BBCode: [URL]…[/URL], [URL=…]…[/URL], [B], [I], [U], [COLOR=…], [IMG] usw.
// In Matrix kommt er als einfacher Text an; Links bleiben als Adresse stehen.

var (
	reURLWithTarget = regexp.MustCompile(`(?is)\[url=([^\]]+)\](.*?)\[/url\]`)
	reURLPlain      = regexp.MustCompile(`(?is)\[url\](.*?)\[/url\]`)
	reTag           = regexp.MustCompile(`(?i)\[/?(b|i|u|s|color(=[^\]]*)?|size(=[^\]]*)?|img|center|left|right|list|\*|table|tr|td|th|hr|time(=[^\]]*)?)\]`)
	reHTTP          = regexp.MustCompile(`(?i)\bhttps?://[^\s\[\]<>"]+`)
)

// BBCodeToText macht aus einer TeamSpeak-Nachricht einfachen Text.
func BBCodeToText(s string) string {
	s = reURLWithTarget.ReplaceAllStringFunc(s, func(m string) string {
		sub := reURLWithTarget.FindStringSubmatch(m)
		target, label := strings.Trim(sub[1], `"'`), sub[2]
		if label == "" || strings.EqualFold(strings.TrimSpace(label), target) {
			return target
		}
		return label + " (" + target + ")"
	})
	s = reURLPlain.ReplaceAllString(s, "$1")
	s = reTag.ReplaceAllString(s, "")
	return s
}

// TextToBBCode macht Adressen in einer ausgehenden Nachricht anklickbar (TeamSpeak verlinkt sie bei
// Query-Nachrichten nicht selbst) und nimmt eckige Klammern nicht als BBCode, indem es nichts anderes
// anfasst.
func TextToBBCode(s string) string {
	return reHTTP.ReplaceAllStringFunc(s, func(u string) string {
		// Satzzeichen am Ende gehören meist nicht zur Adresse.
		trail := ""
		for len(u) > 0 && strings.ContainsRune(".,;:!?)", rune(u[len(u)-1])) {
			trail = u[len(u)-1:] + trail
			u = u[:len(u)-1]
		}
		return "[URL]" + u + "[/URL]" + trail
	})
}

// SplitMessage teilt Text in Stücke von höchstens max Zeichen (TeamSpeak nimmt 1024), bevorzugt an
// Zeilenumbrüchen, sonst an Leerzeichen.
func SplitMessage(s string, max int) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []string
	for utf8.RuneCountInString(s) > max {
		cut := runeIndex(s, max)
		head := s[:cut]
		if i := strings.LastIndex(head, "\n"); i > cut/2 {
			cut = i
		} else if i := strings.LastIndex(head, " "); i > cut/2 {
			cut = i
		}
		out = append(out, strings.TrimSpace(s[:cut]))
		s = strings.TrimSpace(s[cut:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

// runeIndex: Byte-Position nach n Zeichen.
func runeIndex(s string, n int) int {
	i := 0
	for pos := range s {
		if i == n {
			return pos
		}
		i++
	}
	return len(s)
}

// isSpacer erkennt Trenn-Kanäle wie "[spacer0]", "[cspacer]Lobby", "[*spacer1]---".
var reSpacer = regexp.MustCompile(`(?i)^\[[lrc*]?spacer[^\]]*\]`)

func isSpacer(name string) bool { return reSpacer.MatchString(name) }

// spacerTitle: Text eines Spacers ohne Kennung, z. B. "[cspacer]Gaming" → "Gaming".
func spacerTitle(name string) string { return strings.TrimSpace(reSpacer.ReplaceAllString(name, "")) }
