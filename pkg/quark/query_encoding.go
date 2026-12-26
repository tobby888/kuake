package quark

import (
	"net/url"
	"sort"
	"strings"
)

// axiosQueryReplacer undoes percent-escapes axios leaves raw in query values.
// url.QueryEscape already encodes spaces as '+', matching axios.
var axiosQueryReplacer = strings.NewReplacer(
	"%3A", ":", "%2C", ",", "%24", "$", "%5B", "[", "%5D", "]",
)

// encodeQueryAxios reproduces the default axios paramsSerializer used by the
// official renderer: sorted keys (Go url.Values iteration order is sorted for
// determinism), ':' ',' '$' '[' ']' left raw, spaces encoded as '+'.
func encodeQueryAxios(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	first := true
	for _, k := range keys {
		for _, v := range q[k] {
			if !first {
				b.WriteByte('&')
			}
			first = false
			b.WriteString(axiosQueryReplacer.Replace(url.QueryEscape(k)))
			b.WriteByte('=')
			b.WriteString(axiosQueryReplacer.Replace(url.QueryEscape(v)))
		}
	}
	return b.String()
}
