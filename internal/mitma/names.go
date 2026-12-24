package mitma

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const groupSuffix = " agregacion de municipios"

// articles are the lowercase Spanish, Catalan, and Galician articles that upstream moves
// to the end of a name, as in "Prat de Llobregat, El".
var articles = []string{"el", "la", "los", "las", "l'", "a", "o", "os", "as", "els", "les", "sa", "es", "ses"}

// searchNames returns the folded forms under which a published zone name can be found:
// the name itself and, for each of its "/"-separated variants, the spelling that people
// use, with a leading article and without the upstream corruption of a final "à".
func searchNames(name string) []string {
	out := []string{foldText(name)}
	for _, v := range nameVariants(name) {
		base, article := splitArticle(v)
		if hasCorruptedEnding(base) {
			base = strings.TrimSuffix(base, "Í") + "à"
		}
		switch {
		case article == "":
		case strings.HasSuffix(article, "'"):
			base = article + base
		default:
			base = article + " " + base
		}
		out = append(out, foldText(base))
	}
	return out
}

// nameVariants splits a bilingual name and drops the suffix of grouped zones.
func nameVariants(name string) []string {
	variants := strings.Split(strings.TrimSuffix(name, groupSuffix), "/")
	for i, v := range variants {
		variants[i] = strings.TrimSpace(v)
	}
	return variants
}

// splitArticle separates the trailing article of an inverted name. The article is folded,
// and empty when the name is not inverted.
func splitArticle(name string) (base, article string) {
	if i := strings.LastIndex(name, ", "); i > 0 {
		if a := foldText(name[i+2:]); slices.Contains(articles, a) {
			return name[:i], a
		}
	}
	return name, ""
}

// hasCorruptedEnding reports the upstream corruption that turns a final "à" into "Í", as
// in "CalviÍ" for "Calvià".
func hasCorruptedEnding(s string) bool {
	rest, ok := strings.CutSuffix(s, "Í")
	last, _ := utf8.DecodeLastRuneInString(rest)
	return ok && unicode.IsLower(last)
}

// isCorruptedName reports whether any variant of a published name has that corruption.
func isCorruptedName(name string) bool {
	return slices.ContainsFunc(nameVariants(name), func(v string) bool {
		base, _ := splitArticle(v)
		return hasCorruptedEnding(base)
	})
}
