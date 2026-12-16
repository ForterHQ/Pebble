package auth

import (
	"strings"
	"sync"

	"github.com/pebble/pebble/core"
	"golang.org/x/text/language"
)

var notificationLanguages struct {
	sync.Once
	matcher language.Matcher
	codes   []string
}

// Match language, script and region against the built-in template languages.
func matchNotificationLocale(value, region string) (string, bool) {
	if len(value) > 255 {
		return "", false
	}
	tag, err := language.Parse(strings.ReplaceAll(strings.TrimSpace(value), "_", "-"))
	if err != nil || tag == language.Und {
		return "", false
	}
	_, _, explicitRegion := tag.Raw()
	if explicitRegion.String() == "ZZ" && region != "" {
		if r, err := language.ParseRegion(region); err == nil && r.IsCountry() {
			tag, err = language.Compose(tag, r)
			if err != nil {
				return "", false
			}
		}
	}
	notificationLanguages.Do(func() {
		var tags []language.Tag
		for _, row := range notificationLocales() {
			tagCode := row.Code
			if tagCode == "pt" {
				tagCode = "pt-PT"
			} // The built-in pt template is European Portuguese.
			tags = append(tags, language.MustParse(tagCode))
			notificationLanguages.codes = append(notificationLanguages.codes, row.Code)
		}
		notificationLanguages.matcher = language.NewMatcher(tags)
	})
	for _, code := range notificationLanguages.codes {
		if tag.String() == code {
			return code, true
		}
	}
	_, index, confidence := notificationLanguages.matcher.Match(tag)
	if confidence < language.High {
		return "", false
	}
	return notificationLanguages.codes[index], true
}

func notificationRequestLocale(re *core.RequestEvent, locale, region string) (string, error) {
	// An app's selected language wins; browser preference order is the fallback.
	if matched, ok := matchNotificationLocale(locale, region); ok {
		return matched, nil
	}
	header := re.Request.Header.Get("Accept-Language")
	if len(header) <= 8192 {
		// A malformed preference must not discard the other valid languages.
		var valid []string
		for _, entry := range strings.Split(header, ",") {
			if _, _, err := language.ParseAcceptLanguage(entry); err == nil {
				valid = append(valid, entry)
			}
		}
		tags, _, _ := language.ParseAcceptLanguage(strings.Join(valid, ","))
		for _, tag := range tags {
			if matched, ok := matchNotificationLocale(tag.String(), region); ok {
				return matched, nil
			}
		}
	}
	var fallback string
	if err := re.App.DB().NewQuery(`SELECT default_locale FROM _auth_settings WHERE id='default'`).Row(&fallback); err != nil {
		return "", err
	}
	if matched, ok := matchNotificationLocale(fallback, ""); ok {
		return matched, nil
	}
	return "zh-CN", nil
}
