package lang

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// pluralCondition matches an inline condition at the start of a translation
// segment, such as {0}, {1.3}, [1,9], or [4,*], and captures the text after it.
var pluralCondition = regexp.MustCompile(`(?s)^\s*[{\[]\s*([-?\d|*,.]*)\s*[}\]]\s*(.*)$`)

// pluralStrip removes an inline condition from the start of a segment.
var pluralStrip = regexp.MustCompile(`^\s*[{\[]\s*[-?\d|*,.]*\s*[}\]]`)

// choose selects the form of line that matches number in locale, the same way
// Laravel's MessageSelector does. An explicit condition such as {0} or [1,*]
// wins first; otherwise the locale's plural index chooses a plain form,
// falling back to the last form when there are fewer forms than the index
// needs.
func choose(line string, number float64, locale string) string {
	segments := strings.Split(line, "|")

	if value, ok := extract(segments, number); ok {
		return strings.TrimSpace(value)
	}

	plain := make([]string, len(segments))
	for i, segment := range segments {
		plain[i] = pluralStrip.ReplaceAllString(segment, "")
	}

	index := pluralIndex(locale, number)
	if len(plain) == 1 || index >= len(plain) {
		return plain[0]
	}

	return plain[index]
}

// extract returns the text after the first segment whose inline condition
// matches number.
func extract(segments []string, number float64) (string, bool) {
	for _, segment := range segments {
		if value, ok := extractFromString(segment, number); ok {
			return value, true
		}
	}

	return "", false
}

// extractFromString matches one segment's inline condition against number.
func extractFromString(segment string, number float64) (string, bool) {
	match := pluralCondition.FindStringSubmatch(segment)
	if match == nil {
		return "", false
	}

	condition, value := match[1], match[2]

	if strings.Contains(condition, ",") {
		from, to, _ := strings.Cut(condition, ",")
		from, to = strings.TrimSpace(from), strings.TrimSpace(to)

		switch {
		case to == "*" && number >= atof(from):
			return value, true
		case from == "*" && number <= atof(to):
			return value, true
		case from != "*" && to != "*" && number >= atof(from) && number <= atof(to):
			return value, true
		}

		return "", false
	}

	if atof(condition) == number {
		return value, true
	}

	return "", false
}

// atof parses a condition bound, treating an unparsable bound as zero so a
// malformed condition never matches.
func atof(s string) float64 {
	number, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return math.NaN()
	}

	return number
}

// pluralIndex returns the index of the plural form for number in locale,
// ported from Laravel's MessageSelector. Locales use an underscore between the
// language and region, such as zh_HK; a hyphen is accepted too. Unknown
// locales use the first form.
func pluralIndex(locale string, number float64) int {
	n := math.Abs(number)
	i := int(n)

	locale = strings.ReplaceAll(locale, "-", "_")

	switch locale {
	case "az", "az_AZ", "bo", "bo_CN", "bo_IN", "dz", "dz_BT", "id", "id_ID", "ja", "ja_JP", "jv", "ka", "ka_GE", "km", "km_KH", "kn", "kn_IN", "ko", "ko_KR", "ms", "ms_MY", "th", "th_TH", "tr", "tr_CY", "tr_TR", "vi", "vi_VN", "zh", "zh_CN", "zh_HK", "zh_SG", "zh_TW":
		return 0
	case "af", "af_ZA", "bn", "bn_BD", "bn_IN", "bg", "bg_BG", "ca", "ca_AD", "ca_ES", "ca_FR", "ca_IT", "da", "da_DK", "de", "de_AT", "de_BE", "de_CH", "de_DE", "de_LI", "de_LU", "el", "el_CY", "el_GR", "en", "en_AG", "en_AU", "en_BW", "en_CA", "en_DK", "en_GB", "en_HK", "en_IE", "en_IN", "en_NG", "en_NZ", "en_PH", "en_SG", "en_US", "en_ZA", "en_ZM", "en_ZW", "eo", "eo_US", "es", "es_AR", "es_BO", "es_CL", "es_CO", "es_CR", "es_CU", "es_DO", "es_EC", "es_ES", "es_GT", "es_HN", "es_MX", "es_NI", "es_PA", "es_PE", "es_PR", "es_PY", "es_SV", "es_US", "es_UY", "es_VE", "et", "et_EE", "eu", "eu_ES", "eu_FR", "fa", "fa_IR", "fi", "fi_FI", "fo", "fo_FO", "fur", "fur_IT", "fy", "fy_DE", "fy_NL", "gl", "gl_ES", "gu", "gu_IN", "ha", "ha_NG", "he", "he_IL", "hu", "hu_HU", "is", "is_IS", "it", "it_CH", "it_IT", "ku", "ku_TR", "lb", "lb_LU", "ml", "ml_IN", "mn", "mn_MN", "mr", "mr_IN", "nah", "nb", "nb_NO", "ne", "ne_NP", "nl", "nl_AW", "nl_BE", "nl_NL", "nn", "nn_NO", "no", "om", "om_ET", "om_KE", "or", "or_IN", "pa", "pa_IN", "pa_PK", "pap", "pap_AN", "pap_AW", "pap_CW", "ps", "ps_AF", "pt", "pt_BR", "pt_PT", "so", "so_DJ", "so_ET", "so_KE", "so_SO", "sq", "sq_AL", "sq_MK", "sv", "sv_FI", "sv_SE", "sw", "sw_KE", "sw_TZ", "ta", "ta_IN", "ta_LK", "te", "te_IN", "tk", "tk_TM", "ur", "ur_IN", "ur_PK", "zu", "zu_ZA":
		if n == 1 {
			return 0
		}
		return 1
	case "am", "am_ET", "bh", "fil", "fil_PH", "fr", "fr_BE", "fr_CA", "fr_CH", "fr_FR", "fr_LU", "gun", "hi", "hi_IN", "hy", "hy_AM", "ln", "ln_CD", "mg", "mg_MG", "nso", "nso_ZA", "ti", "ti_ER", "ti_ET", "wa", "wa_BE", "xbr":
		if n == 0 || n == 1 {
			return 0
		}
		return 1
	case "be", "be_BY", "bs", "bs_BA", "hr", "hr_HR", "ru", "ru_RU", "ru_UA", "sr", "sr_ME", "sr_RS", "uk", "uk_UA":
		if i%10 == 1 && i%100 != 11 {
			return 0
		}
		if i%10 >= 2 && i%10 <= 4 && (i%100 < 10 || i%100 >= 20) {
			return 1
		}
		return 2
	case "cs", "cs_CZ", "sk", "sk_SK":
		if n == 1 {
			return 0
		}
		if n >= 2 && n <= 4 {
			return 1
		}
		return 2
	case "ga", "ga_IE":
		if n == 1 {
			return 0
		}
		if n == 2 {
			return 1
		}
		return 2
	case "lt", "lt_LT":
		if i%10 == 1 && i%100 != 11 {
			return 0
		}
		if i%10 >= 2 && (i%100 < 10 || i%100 >= 20) {
			return 1
		}
		return 2
	case "sl", "sl_SI":
		if i%100 == 1 {
			return 0
		}
		if i%100 == 2 {
			return 1
		}
		if i%100 == 3 || i%100 == 4 {
			return 2
		}
		return 3
	case "mk", "mk_MK":
		if i%10 == 1 {
			return 0
		}
		return 1
	case "mt", "mt_MT":
		if n == 1 {
			return 0
		}
		if n == 0 || (i%100 > 1 && i%100 < 11) {
			return 1
		}
		if i%100 > 10 && i%100 < 20 {
			return 2
		}
		return 3
	case "lv", "lv_LV":
		if n == 0 {
			return 0
		}
		if i%10 == 1 && i%100 != 11 {
			return 1
		}
		return 2
	case "pl", "pl_PL":
		if n == 1 {
			return 0
		}
		if i%10 >= 2 && i%10 <= 4 && (i%100 < 12 || i%100 > 14) {
			return 1
		}
		return 2
	case "cy", "cy_GB":
		if n == 1 {
			return 0
		}
		if n == 2 {
			return 1
		}
		if n == 8 || n == 11 {
			return 2
		}
		return 3
	case "ro", "ro_RO":
		if n == 1 {
			return 0
		}
		if n == 0 || (i%100 > 0 && i%100 < 20) {
			return 1
		}
		return 2
	case "ar", "ar_AE", "ar_BH", "ar_DZ", "ar_EG", "ar_IN", "ar_IQ", "ar_JO", "ar_KW", "ar_LB", "ar_LY", "ar_MA", "ar_OM", "ar_QA", "ar_SA", "ar_SD", "ar_SS", "ar_SY", "ar_TN", "ar_YE":
		if n == 0 {
			return 0
		}
		if n == 1 {
			return 1
		}
		if n == 2 {
			return 2
		}
		if i%100 >= 3 && i%100 <= 10 {
			return 3
		}
		if i%100 >= 11 && i%100 <= 99 {
			return 4
		}
		return 5
	}

	return 0
}
