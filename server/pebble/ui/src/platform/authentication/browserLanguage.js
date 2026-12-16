export function browserNotificationLanguage() {
    const locale = navigator.languages?.[0] || navigator.language || Intl.DateTimeFormat().resolvedOptions().locale;
    let region = "";
    try {
        region = new Intl.Locale(locale).region
            || new Intl.Locale(Intl.DateTimeFormat().resolvedOptions().locale).region || "";
    } catch {}
    return { locale, region };
}

export function matchSystemNotificationLocale(locales, fallback) {
    const systemLocales = [
        ...(navigator.languages || []),
        navigator.language,
        Intl.DateTimeFormat().resolvedOptions().locale,
    ]
        .filter(Boolean);
    const byCode = new Map(locales.map(locale => [locale.code.toLowerCase(), locale.code]));
    for (const candidate of systemLocales) {
        const normalized = candidate.replaceAll("_", "-").toLowerCase();
        if (byCode.has(normalized)) return byCode.get(normalized);
        let requested;
        try {
            requested = new Intl.Locale(candidate).maximize();
        } catch {
            continue;
        }
        const ranked = locales.map(locale => {
            let supported;
            try {
                supported = new Intl.Locale(locale.code).maximize();
            } catch {
                return { locale, rank: -1 };
            }
            if (requested.language !== supported.language) return { locale, rank: -1 };
            let rank = 1;
            if (requested.script === supported.script) rank += 2;
            if (requested.region === supported.region) rank += 1;
            return { locale, rank };
        }).sort((a, b) => b.rank - a.rank);
        if (ranked[0]?.rank > 0) return ranked[0].locale.code;
    }
    return byCode.get(String(fallback).toLowerCase()) || locales[0]?.code || "zh-CN";
}
