package ops

import (
	"github.com/ZhijieGears/search/internal/snowball"
	"github.com/ZhijieGears/search/internal/snowball/arabic"
	"github.com/ZhijieGears/search/internal/snowball/armenian"
	"github.com/ZhijieGears/search/internal/snowball/basque"
	"github.com/ZhijieGears/search/internal/snowball/catalan"
	"github.com/ZhijieGears/search/internal/snowball/czech"
	"github.com/ZhijieGears/search/internal/snowball/danish"
	"github.com/ZhijieGears/search/internal/snowball/dutch"
	"github.com/ZhijieGears/search/internal/snowball/english"
	"github.com/ZhijieGears/search/internal/snowball/esperanto"
	"github.com/ZhijieGears/search/internal/snowball/estonian"
	"github.com/ZhijieGears/search/internal/snowball/finnish"
	"github.com/ZhijieGears/search/internal/snowball/french"
	"github.com/ZhijieGears/search/internal/snowball/german"
	"github.com/ZhijieGears/search/internal/snowball/greek"
	"github.com/ZhijieGears/search/internal/snowball/hindi"
	"github.com/ZhijieGears/search/internal/snowball/hungarian"
	"github.com/ZhijieGears/search/internal/snowball/indonesian"
	"github.com/ZhijieGears/search/internal/snowball/irish"
	"github.com/ZhijieGears/search/internal/snowball/italian"
	"github.com/ZhijieGears/search/internal/snowball/lithuanian"
	"github.com/ZhijieGears/search/internal/snowball/nepali"
	"github.com/ZhijieGears/search/internal/snowball/norwegian"
	"github.com/ZhijieGears/search/internal/snowball/persian"
	"github.com/ZhijieGears/search/internal/snowball/polish"
	"github.com/ZhijieGears/search/internal/snowball/portuguese"
	"github.com/ZhijieGears/search/internal/snowball/romanian"
	"github.com/ZhijieGears/search/internal/snowball/russian"
	"github.com/ZhijieGears/search/internal/snowball/serbian"
	"github.com/ZhijieGears/search/internal/snowball/sesotho"
	"github.com/ZhijieGears/search/internal/snowball/spanish"
	"github.com/ZhijieGears/search/internal/snowball/swedish"
	"github.com/ZhijieGears/search/internal/snowball/tamil"
	"github.com/ZhijieGears/search/internal/snowball/turkish"
	"github.com/ZhijieGears/search/internal/snowball/ukrainian"
	"github.com/ZhijieGears/search/internal/snowball/yiddish"
)

// stemmer gives the stemmer of Snowball 3.2.1 for a language, generated into internal/snowball (generate.sh there). A
// switch, not a map: a map would be built at init.
func stemmer(lang string) func(*snowball.Env) bool {
	switch lang {
	case "ar":
		return arabic.Stem
	case "hy":
		return armenian.Stem
	case "eu":
		return basque.Stem
	case "ca":
		return catalan.Stem
	case "cs":
		return czech.Stem
	case "da":
		return danish.Stem
	case "nl":
		return dutch.Stem
	case "en":
		return english.Stem
	case "eo":
		return esperanto.Stem
	case "et":
		return estonian.Stem
	case "fi":
		return finnish.Stem
	case "fr":
		return french.Stem
	case "de":
		return german.Stem
	case "el":
		return greek.Stem
	case "hi":
		return hindi.Stem
	case "hu":
		return hungarian.Stem
	case "id":
		return indonesian.Stem
	case "ga":
		return irish.Stem
	case "it":
		return italian.Stem
	case "lt":
		return lithuanian.Stem
	case "ne":
		return nepali.Stem
	case "no", "nb", "nn":
		return norwegian.Stem
	case "fa":
		return persian.Stem
	case "pl":
		return polish.Stem
	case "pt":
		return portuguese.Stem
	case "ro":
		return romanian.Stem
	case "ru":
		return russian.Stem
	case "sr":
		return serbian.Stem
	case "st":
		return sesotho.Stem
	case "es":
		return spanish.Stem
	case "sv":
		return swedish.Stem
	case "ta":
		return tamil.Stem
	case "tr":
		return turkish.Stem
	case "uk":
		return ukrainian.Stem
	case "yi":
		return yiddish.Stem
	}
	return nil
}

func stem(lang, word string) string {
	f := stemmer(lang)
	if f == nil {
		return word
	}
	env := snowball.NewEnv(word)
	f(env)
	if env.Current() == "" {
		return word
	}
	return env.Current()
}
