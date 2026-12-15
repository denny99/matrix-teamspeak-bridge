// Package tsquery spricht das ServerQuery-Protokoll von TeamSpeak (TS3 ab 3.3 und TS6), hier über SSH.
//
// Ein Befehl ist eine Zeile: Name, dann Parameter key=value, getrennt durch Leerzeichen; mehrere
// Datensätze trennt "|". Jede Antwort endet mit "error id=<n> msg=<text>". Ereignisse kommen jederzeit
// als Zeilen, die mit "notify" beginnen.
package tsquery

import "strings"

// Escape maskiert einen Wert für ServerQuery: \ / Leerzeichen | und Steuerzeichen.
func Escape(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '/':
			b.WriteString(`\/`)
		case ' ':
			b.WriteString(`\s`)
		case '|':
			b.WriteString(`\p`)
		case '\a':
			b.WriteString(`\a`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\v':
			b.WriteString(`\v`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Unescape kehrt Escape um. Unbekannte Folgen bleiben, wie sie sind.
func Unescape(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case '\\':
			b.WriteByte('\\')
		case '/':
			b.WriteByte('/')
		case 's':
			b.WriteByte(' ')
		case 'p':
			b.WriteByte('|')
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// Record ist ein Datensatz: key → value (unmaskiert). Schalter ohne Wert (z. B. "-topic") stehen mit "".
type Record map[string]string

// ParseRecords zerlegt eine Antwortzeile in Datensätze ("|" trennt). Leere Zeile → nil.
func ParseRecords(line string) []Record {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	parts := strings.Split(line, "|")
	out := make([]Record, 0, len(parts))
	for _, p := range parts {
		out = append(out, ParseRecord(p))
	}
	return out
}

// ParseRecord zerlegt einen Datensatz "a=1 b=x\sy c".
func ParseRecord(s string) Record {
	r := Record{}
	for _, f := range strings.Fields(s) {
		k, v, _ := strings.Cut(f, "=")
		r[k] = Unescape(v)
	}
	return r
}

// Command baut eine Befehlszeile. args sind abwechselnd key, value; ein value "" ohne key=-Form
// ist nicht vorgesehen, Schalter wie "-topic" kommen als key mit value "\x00".
func Command(name string, args ...string) string {
	var b strings.Builder
	b.WriteString(name)
	for i := 0; i+1 < len(args); i += 2 {
		b.WriteByte(' ')
		if args[i+1] == Flag {
			b.WriteString(args[i])
			continue
		}
		b.WriteString(args[i])
		b.WriteByte('=')
		b.WriteString(Escape(args[i+1]))
	}
	return b.String()
}

// Flag als Wert in Command schreibt nur den Schlüssel (für Schalter wie "-topic").
const Flag = "\x00"
