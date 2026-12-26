# Merges the given config over the defaults and checks it. Input: null. Arguments: $defaults (slurped), $given.
def bad($key; $why): error("config " + $key + ": " + $why);
def local_url: test("^http://(127\\.0\\.0\\.1|localhost|\\[::1\\]):[0-9]{1,5}(/[A-Za-z0-9._~-]+)*\\z");
def public_url: local_url or test("^https://[A-Za-z0-9-]+(\\.[A-Za-z0-9-]+)+(:[0-9]{1,5})?(/[A-Za-z0-9._~-]+)*\\z");
def key_file: . == "" or test("^tokens-router(-[a-z0-9]+)*\\z");
def text($key): if type == "string" then . else bad($key; "must be a string") end;

$defaults[0] * ($given | if type == "object" then . else bad("KOMBINAT_CONFIG"; "is not an object") end)
| if (.endpoint.url | text("endpoint.url") | local_url) then . else bad("endpoint.url"; "must be http://127.0.0.1:PORT/PATH (or localhost, [::1]), without a / at the end") end
| if (.public.url | text("public.url") | . == "" or public_url) then . else bad("public.url"; "must be an https URL without user, query or a / at the end, or empty") end
| if (.endpoint.key_file | text("endpoint.key_file") | key_file) then . else bad("endpoint.key_file"; "must be tokens-router, tokens-router-NAME or empty") end
| if (.public.key_file | text("public.key_file") | key_file) then . else bad("public.key_file"; "must be tokens-router, tokens-router-NAME or empty") end
| if .public.key_file != "" and .public.key_file == .endpoint.key_file then bad("public.key_file"; "is the endpoint's key") else . end
| if (.router.url | text("router.url") | local_url) then . else bad("router.url"; "must be http://127.0.0.1:PORT/PATH (or localhost, [::1]), without a / at the end") end
| if (.router.key_file | text("router.key_file") | key_file) then . else bad("router.key_file"; "must be tokens-router, tokens-router-NAME or empty") end
| if .router.key_file != "" and (.router.key_file == .endpoint.key_file or .router.key_file == .public.key_file) then bad("router.key_file"; "is another backend's key") else . end
| if (.agents | type) == "array" and (.agents | length) <= 50 then . else bad("agents"; "must be a list of at most 50") end
| reduce range(.agents | length) as $i (.;
    .agents[$i] as $a | "agents[\($i)]" as $k
    | if ($a | type) != "object" then bad($k; "must be a table")
      elif ($a.name | type) != "string" or ($a.name | test("^[a-z][a-z0-9]*(-[a-z0-9]+)*\\z") | not) then bad($k + ".name"; "must be kebab-case")
      elif ($a.backend | IN("endpoint", "public", "router") | not) then bad($k + ".backend"; "must be endpoint, public or router")
      elif ($a.model | type) != "string" or ($a.model | test("^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}\\z") | not) then bad($k + ".model"; "must be letters, digits and ._:/@+-")
      elif ($a.timeout_seconds | type) != "number" or ($a.timeout_seconds | . != floor or . < 10 or . > 3600) then bad($k + ".timeout_seconds"; "must be a whole number from 10 to 3600")
      elif ($a.description // "" | type) != "string" or ($a.description // "" | utf8bytelength > 250 or test("[[:cntrl:]]")) then bad($k + ".description"; "must be one line of at most 250 bytes")
      else . end)
| if (.agents | map(.name) | length == (unique | length)) then . else bad("agents"; "a name is listed twice") end
