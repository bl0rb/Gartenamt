package services

import (
	"strings"

	"github.com/jung-kurt/gofpdf"
)

// pdfErsatz nennt je Umschrift die Buchstaben, die in der Schrift der PDFs
// fehlen. Kyrillisch und Griechisch folgen der Umschrift in Reisepässen
// (ICAO Doc 9303).
var pdfErsatz = pdfErsatzTabelle(map[string]string{
	"A": "ĀĂĄǍẠẢẤẦẨẪẬẮẰẲẴẶАΑΆ", "a": "āăąǎạảấầẩẫậắằẳẵặаαά",
	"B": "БḂ", "b": "бḃ",
	"C": "ĆĈĊČЋ", "c": "ćĉċčћ",
	"D": "ĎĐДΔ", "d": "ďđдδ",
	"E": "ĒĔĖĘĚẸẺẼẾỀỂỄỆЕЁЭΕΈ", "e": "ēĕėęěẹẻẽếềểễệеёэεέ",
	"F": "ФΦ", "f": "фφ",
	"G": "ĜĞĠĢǦГҐΓ", "g": "ĝğġģǧгґγ",
	"H": "ĤĦ", "h": "ĥħ",
	"I": "ĨĪĬĮİǏỈỊИІЇЙΗΉΙΊΪ", "i": "ĩīĭįıǐỉịиіїйηήιίϊΐ",
	"J": "ĴЈ", "j": "ĵј",
	"K": "ĶКΚ", "k": "ķкκ",
	"L": "ĹĻĽĿŁЛΛ", "l": "ĺļľŀłлλ",
	"M": "МΜ", "m": "мμ",
	"N": "ŃŅŇŊНΝ", "n": "ńņňŋнν",
	"O": "ŌŎŐƠǑỌỎỐỒỔỖỘỚỜỞỠỢОΟΌΩΏ", "o": "ōŏőơǒọỏốồổỗộớờởỡợоοόωώ",
	"P": "ПΠ", "p": "пπ",
	"R": "ŔŖŘРΡ", "r": "ŕŗřрρ",
	"S": "ŚŜŞȘСΣ", "s": "śŝşșсσς",
	"T": "ŢŤŦȚТΤ", "t": "ţťŧțтτ",
	"U": "ŨŪŬŮŰŲƯǓỤỦỨỪỬỮỰУЎ", "u": "ũūŭůűųưǔụủứừửữựуў",
	"V": "ВΒ", "v": "вβ",
	"W": "ŴẀẂẄ", "w": "ŵẁẃẅ",
	"X": "Ξ", "x": "ξ",
	"Y": "ŶỲỴỶỸЫΥΎΫ", "y": "ŷỳỵỷỹыυύϋΰ",
	"Z": "ŹŻЗΖ", "z": "źżзζ",
	"SS": "ẞ",
	"Zh": "Ж", "zh": "ж", "Kh": "Х", "kh": "х", "Ts": "Ц", "ts": "ц", "Ch": "ЧΧ", "ch": "чχ",
	"Sh": "Ш", "sh": "ш", "Shch": "Щ", "shch": "щ", "Ie": "ЄЪ", "ie": "єъ", "Iu": "Ю", "iu": "ю",
	"Ia": "Я", "ia": "я", "Lj": "Љ", "lj": "љ", "Nj": "Њ", "nj": "њ", "Dj": "Ђ", "dj": "ђ",
	"Dz": "Џ", "dz": "џ", "Th": "Θ", "th": "θ", "Ps": "Ψ", "ps": "ψ",
	"": "Ьь\u200b\u200c\u200d\ufeff", "-": "\u2010\u2011\u2212", " ": "\u2002\u2003\u2007\u2008\u2009\u200a\u202f",
})

func pdfErsatzTabelle(gruppen map[string]string) map[rune]string {
	tabelle := make(map[rune]string)
	for ersatz, zeichen := range gruppen {
		for _, r := range zeichen {
			tabelle[r] = ersatz
		}
	}
	return tabelle
}

// pdfZusammensetzen fasst Umlaute zusammen, die als Grundbuchstabe plus
// Trema ankommen (z.B. aus macOS kopierte Texte).
var pdfZusammensetzen = strings.NewReplacer("A\u0308", "Ä", "O\u0308", "Ö", "U\u0308", "Ü", "a\u0308", "ä", "o\u0308", "ö", "u\u0308", "ü")

// PDFTranslator übersetzt Text in den Zeichensatz der PDF-Standardschriften
// (CP1252). gofpdf ersetzt dort fehlende Zeichen durch Punkte und macht aus
// "Yıldırım" "Y.ld.r.m"; hier werden Buchstaben stattdessen umschrieben. Was
// auch keine Umschrift hat, erscheint als "?".
func PDFTranslator(pdf *gofpdf.Fpdf) func(string) string {
	cp1252 := pdf.UnicodeTranslatorFromDescriptor("")
	return func(text string) string {
		var b strings.Builder
		for _, r := range pdfZusammensetzen.Replace(text) {
			if r >= 0x0300 && r <= 0x036f { // übrige Akzente ohne eigenes Zeichen
				continue
			}
			if zeichen := cp1252(string(r)); r == '.' || zeichen != "." {
				b.WriteString(zeichen)
			} else if ersatz, ok := pdfErsatz[r]; ok {
				b.WriteString(ersatz)
			} else {
				b.WriteByte('?')
			}
		}
		return b.String()
	}
}
