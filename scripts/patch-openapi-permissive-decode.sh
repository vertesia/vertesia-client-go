#!/usr/bin/env bash
set -euo pipefail

openapi_dir="${1:-openapi}"

if [[ ! -d "$openapi_dir" ]]; then
  echo "OpenAPI output directory not found: $openapi_dir" >&2
  exit 1
fi

find "$openapi_dir" -name 'model_*.go' -print0 | xargs -0 perl -0pi -e '
  s/\n\t"bytes"//g;
  s/decoder := json\.NewDecoder\(bytes\.NewReader\(data\)\)\n\tdecoder\.DisallowUnknownFields\(\)\n\terr = decoder\.Decode\(&([A-Za-z0-9_]+)\)/err = json.Unmarshal(data, &$1)/g;
'

# The validate:"regexp=..." tags copy the spec's patterns, which describe what the server accepts
# today; a newer server can widen them. Union decoders run validator.Validate on the branch they
# decode, which recurses into nested structs and lists, so one value outside a stale pattern failed
# the whole response, such as a list of completion results holding an audio result with an https
# value. Drop the tags: the server validates what it receives, and Go never validated requests.
# From 7.28 a nullable string carries its pattern in a validate:"nullableRegexp=..." tag, which only
# the union decoders' own validator knows: drop those as well.
find "$openapi_dir" -name 'model_*.go' -print0 | xargs -0 perl -pi -e '
  s{\s+validate:"(?:nullableRegexp|regexp)=(?:[^"\\]|\\.)*"}{}g;
'

# The generated decoders check that each required property is present, but a null passed that check
# and decoded as the zero value: "mime_type": null became "". The regexp tags happened to reject some
# of those values. Reject null for each required property that the spec does not let be null and
# whose Go type cannot hold it.
go run "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/patch-required-null/main.go" -dir "$openapi_dir" \
  -spec "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../spec/vertesia-openapi.json"

# enumUnknownDefaultCase replaces a value added by a newer server with the unknown_default_open_api
# placeholder, so a read-modify-write sends the placeholder back. The enum types are strings: keep
# the value as received. IsValid() still reports it as unknown to this client version.
find "$openapi_dir" -name 'model_*.go' -print0 | xargs -0 perl -0pi -e '
  s/\n\n\t\*v = [A-Z0-9_]+_UNKNOWN_DEFAULT_OPEN_API\n\treturn nil\n\}/\n\n\t*v = enumTypeValue\n\treturn nil\n}/g;
'

# From 7.26 a model also checks its string enum properties before decoding, so a value added by a
# newer server failed the whole response before the enum type could keep it, and so did a property
# that allows a single value today. Drop the checks, which 7.22 did not have: the unions dispatch on
# their discriminators and literal tags without them.
go run "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/patch-open-enums/main.go" -dir "$openapi_dir"

# Keep the Go API that 7.22 generated, which later releases changed without a change in the spec:
# - an optional map property is a map, not a pointer to one, so SetX(nil) leaves it out instead of
#   sending null;
# - a JSON value in a map is an interface{}, not a pointer to one: nil already holds JSON null.
go run "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/patch-map-pointers/main.go" -dir "$openapi_dir"
find "$openapi_dir" -name '*.go' -print0 | xargs -0 perl -pi -e '
  s/map\[string\]\*interface\{\}/map[string]interface{}/g;
'

if [[ -f "$openapi_dir/utils.go" ]]; then
  perl -0pi -e '
    s#// A wrapper for strict JSON decoding#// A wrapper for JSON decoding used by generated union models#;
    s/\n\tdec\.DisallowUnknownFields\(\)//g;
  ' "$openapi_dir/utils.go"
fi

# Dispatch ModelOptions by its published discriminator without weakening validation
# for unrelated oneOf models through the generator-wide lookup option.
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ -f "$openapi_dir/model_model_options.go" ]]; then
  go run "$script_dir/patch-model-options/main.go" -model "$openapi_dir/model_model_options.go" -spec "$script_dir/../spec/vertesia-openapi.json"
fi

client_file="$openapi_dir/client.go"
if [[ -f "$client_file" ]]; then
  perl -0pi -e '
    s/headers\[h\] = \[\]string\{v\}/headers.Set(h, v)/g;
    s/for header, value := range c\.cfg\.DefaultHeader \{\n\t\tlocalVarRequest\.Header\.Add\(header, value\)\n\t\}/for header, value := range c.cfg.DefaultHeader {\n\t\tif localVarRequest.Header.Get(header) == "" {\n\t\t\tlocalVarRequest.Header.Add(header, value)\n\t\t}\n\t}/g;
    s/httputil\.DumpRequestOut\(request, true\)/dumpRedactedRequestOut(request)/g;
    s/httputil\.DumpResponse\(resp, true\)/dumpRedactedResponse(resp)/g;
  ' "$client_file"

  if ! grep -q "func dumpRedactedRequestOut" "$client_file"; then
    perl -0pi -e 's#\n// callAPI do the request\.#\nconst redactedDebugValue = "<redacted>"\n\nfunc dumpRedactedRequestOut(request *http.Request) ([]byte, error) {\n\tsanitized := &http.Request{\n\t\tMethod:     request.Method,\n\t\tURL:        redactedDebugURL(request.URL),\n\t\tProto:      request.Proto,\n\t\tProtoMajor: request.ProtoMajor,\n\t\tProtoMinor: request.ProtoMinor,\n\t\tHeader:     redactedDebugHeader(request.Header),\n\t\tHost:       request.Host,\n\t}\n\treturn httputil.DumpRequestOut(sanitized, false)\n}\n\nfunc dumpRedactedResponse(resp *http.Response) ([]byte, error) {\n\tsanitized := &http.Response{\n\t\tStatus:        resp.Status,\n\t\tStatusCode:    resp.StatusCode,\n\t\tProto:         resp.Proto,\n\t\tProtoMajor:    resp.ProtoMajor,\n\t\tProtoMinor:    resp.ProtoMinor,\n\t\tHeader:        redactedDebugHeader(resp.Header),\n\t\tContentLength: -1,\n\t}\n\treturn httputil.DumpResponse(sanitized, false)\n}\n\nfunc redactedDebugHeader(header http.Header) http.Header {\n\tif header == nil {\n\t\treturn nil\n\t}\n\tredacted := make(http.Header, len(header))\n\tfor name, values := range header {\n\t\tcopied := append([]string(nil), values...)\n\t\tif isSensitiveDebugName(name) {\n\t\t\tfor i := range copied {\n\t\t\t\tcopied[i] = redactedDebugValue\n\t\t\t}\n\t\t}\n\t\tredacted[name] = copied\n\t}\n\treturn redacted\n}\n\nfunc redactedDebugURL(original *url.URL) *url.URL {\n\tif original == nil {\n\t\treturn nil\n\t}\n\tredacted := *original\n\tif redacted.User != nil {\n\t\tusername := redacted.User.Username()\n\t\tif _, hasPassword := redacted.User.Password(); hasPassword {\n\t\t\tredacted.User = url.UserPassword(username, redactedDebugValue)\n\t\t}\n\t}\n\tquery := redacted.Query()\n\tchanged := false\n\tfor name, values := range query {\n\t\tif isSensitiveDebugName(name) {\n\t\t\tfor i := range values {\n\t\t\t\tvalues[i] = redactedDebugValue\n\t\t\t}\n\t\t\tquery[name] = values\n\t\t\tchanged = true\n\t\t}\n\t}\n\tif changed {\n\t\tredacted.RawQuery = query.Encode()\n\t}\n\treturn &redacted\n}\n\nfunc isSensitiveDebugName(name string) bool {\n\tnormalized := strings.ToLower(name)\n\tnormalized = strings.NewReplacer("-", "", "_", "").Replace(normalized)\n\tswitch normalized {\n\tcase "authorization", "proxyauthorization", "cookie", "setcookie", "xapikey", "xauthtoken":\n\t\treturn true\n\t}\n\treturn strings.Contains(normalized, "apikey") ||\n\t\tstrings.Contains(normalized, "token") ||\n\t\tstrings.Contains(normalized, "secret") ||\n\t\tstrings.Contains(normalized, "password")\n}\n\n// callAPI do the request.#' "$client_file"
  fi
fi

# From 7.28, NewAPIClient without an http.Client copies http.DefaultClient and replaces its redirect
# policy with one that strips this client's credentials from a redirect to another origin. Before,
# the client used http.DefaultClient itself, so a CheckRedirect the application set on it, such as
# one that refuses redirects, applied to this client too. Keep it: the application's policy decides
# first, then the credentials are stripped. The policy lives in a closure, not in a field, so that
# APIClient stays comparable, as it was with 7.22.
if [[ -f "$client_file" ]] && grep -q 'httpClient.CheckRedirect = c.checkRedirect$' "$client_file"; then
  perl -0pi -e '
    s/(\t\thttpClient := \*http\.DefaultClient\n)\t\thttpClient\.CheckRedirect = c\.checkRedirect\n/$1\t\tappCheckRedirect := httpClient.CheckRedirect\n\t\thttpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {\n\t\t\treturn c.checkRedirectAfter(appCheckRedirect, req, via)\n\t\t}\n/;
    s/(func \(c \*APIClient\) checkRedirect\(req \*http\.Request, via \[\]\*http\.Request\) error \{\n)\tif len\(via\) >= 10 \{\n(\t\treturn errors\.New\("stopped after 10 redirects"\)\n\t\})/$1\treturn c.checkRedirectAfter(nil, req, via)\n}\n\n\/\/ checkRedirectAfter runs the application\x27s redirect policy, when it set one on http.DefaultClient, in place\n\/\/ of the limit of 10 redirects, then strips this client\x27s credentials from a redirect to another origin.\nfunc (c *APIClient) checkRedirectAfter(app func(*http.Request, []*http.Request) error, req *http.Request,\n\tvia []*http.Request) error {\n\tif app != nil {\n\t\tif err := app(req, via); err != nil {\n\t\t\treturn err\n\t\t}\n\t} else if len(via) >= 10 {\n$2/;
  ' "$client_file"
  for marker in 'appCheckRedirect := httpClient.CheckRedirect' 'return c.checkRedirectAfter(appCheckRedirect, req, via)' 'func (c *APIClient) checkRedirectAfter('; do
    if ! grep -qF "$marker" "$client_file"; then
      echo "client.go: the redirect policy has an unexpected form; update the CheckRedirect patch" >&2
      exit 1
    fi
  done
fi

# Required version headers are supplied by facade configuration before generated validation.
# Explicit per-request versions still take precedence, and raw clients without either still fail.
find "$openapi_dir" -name 'api_*.go' -print0 | xargs -0 perl -0pi -e '
  s/\tif r\.xApiVersion == nil \{\n(\t\treturn [^\n]+\n)\t\}/\tif r.xApiVersion == nil {\n\t\tversion := a.client.cfg.DefaultHeader["x-api-version"]\n\t\tif version == "" {\n\t$1\t\t}\n\t\tr.xApiVersion = \&version\n\t}/g;
'

# A newer server can return a union variant this client does not know. Keep it in a Raw field
# instead of failing the whole response, and dispatch published discriminators: the generated
# decoder fails when several branches match, which happens whenever they share required fields
# (every AgentRunResponse matched both its supervised and programmatic branches).
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
go run "$script_dir/patch-unions/main.go" -dir "$openapi_dir" -spec "$script_dir/../spec/vertesia-openapi.json"

# openapi-generator guards a required nullable list, map or free-form property with a nil check in
# ToMap, so a nil value drops a property the server requires and null cannot be sent (clearing an
# installation's tool allowlist, a tool use without input). Write required properties always; nil
# encodes as null. Optional properties keep their guard.
go run "$script_dir/patch-required-nullable-write/main.go" -dir "$openapi_dir"
