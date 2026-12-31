package suspect

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	ruleEncodedCode     = "encoded-code"
	ruleRunsRequest     = "runs-request"
	ruleCallsRequest    = "calls-request"
	ruleWebshellMark    = "webshell-mark"
	ruleReverseShell    = "reverse-shell"
	ruleIncludesRequest = "includes-request"
	ruleDecodesRequest  = "decodes-request"
	ruleCharacterChain  = "character-chain"
	ruleHexEscapes      = "hex-escapes"
	ruleNestedCalls     = "nested-calls"
	ruleEncodedBlock    = "encoded-block"
	ruleSmallUploader   = "small-uploader"
	rulePHPInUploads    = "php-in-uploads"
	ruleHiddenPHP       = "hidden-php"
	ruleWebshellName    = "webshell-name"
	rulePHPInImage      = "php-in-image"
	rulePrependedPHP    = "prepended-php"
	rulePHPHandler      = "php-handler"
	ruleTooLarge        = "too-large"
	ruleUnreadable      = "unreadable"
)

//nolint:gochecknoglobals // Only read after initialization.
var descriptions = map[string]string{
	ruleEncodedCode:     "ejecuta código codificado",
	ruleRunsRequest:     "ejecuta lo que llega en la petición",
	ruleCallsRequest:    "llama como función a lo que llega en la petición",
	ruleWebshellMark:    "contiene la marca de una webshell conocida",
	ruleReverseShell:    "abre una shell remota",
	ruleIncludesRequest: "incluye el fichero que indica la petición",
	ruleDecodesRequest:  "decodifica lo que llega en la petición",
	ruleCharacterChain:  "oculta texto con una cadena de chr()",
	ruleHexEscapes:      "oculta texto con escapes hexadecimales",
	ruleNestedCalls:     "encadena llamadas a funciones variables",
	ruleEncodedBlock:    "guarda un bloque codificado largo junto a eval()",
	ruleSmallUploader:   "es un PHP mínimo que guarda ficheros subidos",
	rulePHPInUploads:    "es código PHP en un directorio de subidas",
	ruleHiddenPHP:       "es un PHP oculto",
	ruleWebshellName:    "tiene un nombre habitual en webshells",
	rulePHPInImage:      "contiene código PHP dentro de una imagen",
	rulePrependedPHP:    "hace que un PHP se ejecute en cada petición",
	rulePHPHandler:      "hace que se ejecuten como PHP ficheros que no lo son",
	ruleTooLarge:        "es demasiado grande para revisarlo",
	ruleUnreadable:      "no se pudo leer para revisarlo",
}

type fileKind int

const (
	kindOther fileKind = iota
	kindPHP
	kindImage
	kindDirectives
)

// signature is tried only when the lowercase content holds one word of every group: most files miss them, and
// that search costs far less than the expression.
type signature struct {
	expression *regexp.Regexp
	rule       string
	level      string
	words      [][]string
}

const (
	requestVariable = `\$_(?:POST|GET|REQUEST|COOKIE)`
	filesVariable   = `\$_FILES`
	// PHP identifiers can include any non-ASCII byte, so a word boundary alone is insufficient.
	variableEnd = `(?:$|[^\w\x80-\x{10FFFF}])`
)

//nolint:gochecknoglobals // Compiled once and only read after initialization.
var (
	requestWords   = []string{"$_post", "$_get", "$_request", "$_cookie", "$_files", "$_server"}
	filesReference = regexp.MustCompile(filesVariable + variableEnd)

	signatures = []signature{
		{
			regexp.MustCompile(`(?i)\b(?:eval|assert)\s*\(\s*(?:@\s*)?(?:["']\s*\?>\s*["']\s*\.\s*)?` +
				`(?:base64_decode|gzinflate|gzuncompress|gzdecode|str_rot13|strrev|hex2bin|rawurldecode|` +
				`convert_uudecode)\s*\(`),
			ruleEncodedCode, LevelHigh,
			[][]string{{"eval", "assert"}, {
				"base64_decode", "gzinflate", "gzuncompress", "gzdecode", "str_rot13", "strrev", "hex2bin",
				"rawurldecode", "convert_uudecode",
			}},
		},
		{
			regexp.MustCompile(`\b(?i:eval|assert|create_function|system|passthru|shell_exec|exec|popen|proc_open|` +
				`pcntl_exec)\s*\(\s*(?:@\s*)?(?:(?i:stripslashes|trim|base64_decode|urldecode)\s*\(\s*)?` +
				`(?:(?:` + requestVariable + `|` + filesVariable + `)` + variableEnd + `|\$_SERVER\s*\[\s*['"]HTTP_)`),
			ruleRunsRequest, LevelHigh,
			[][]string{requestWords, {"eval", "assert", "create_function", "system", "passthru", "exec", "open"}},
		},
		{
			regexp.MustCompile(requestVariable + `\s*\[\s*['"]?[\w-]{1,40}['"]?\s*\]\s*\(`),
			ruleCallsRequest, LevelHigh,
			[][]string{requestWords},
		},
		{
			regexp.MustCompile(`\bFilesMan\b|(?i:c99shell|r57shell|b374k|IndoXploit|AnonymousFox|p0wny@shell|weevely|` +
				`Alfa[ -]?Shell|SmEvK_PaThAn|0byt3m1n1|\bWSO [0-9]\.[0-9]|<title>[^<]{0,20}(?:web ?shell|c99|r57))`),
			ruleWebshellMark, LevelHigh,
			[][]string{{
				"filesman", "c99", "r57", "b374k", "indoxploit", "anonymousfox", "p0wny", "weevely", "alfa",
				"smevk", "0byt3m1n1", "wso ", "<title>",
			}},
		},
		{
			regexp.MustCompile(`(?is)/dev/tcp/|proc_open\s*\(\s*['"](?:/bin/)?(?:ba)?sh\b|` +
				`fsockopen\s*\([^;]{0,200};.{0,400}?(?:/bin/(?:ba)?sh|['"](?:ba)?sh -i)`),
			ruleReverseShell, LevelHigh,
			[][]string{{"/dev/tcp/", "proc_open", "fsockopen"}},
		},
		{
			regexp.MustCompile(`\b(?i:include|include_once|require|require_once)\b\s*\(?\s*` +
				requestVariable + variableEnd),
			ruleIncludesRequest, LevelLow,
			[][]string{requestWords, {"include", "require"}},
		},
		{
			regexp.MustCompile(`\b(?i:base64_decode|str_rot13|gzinflate|gzuncompress|hex2bin)\s*\(\s*` +
				requestVariable + variableEnd),
			ruleDecodesRequest, LevelLow,
			[][]string{requestWords, {"base64_decode", "str_rot13", "gzinflate", "gzuncompress", "hex2bin"}},
		},
		{
			regexp.MustCompile(`(?i)(?:chr\s*\(\s*\d+\s*\)\s*\.\s*){12}`),
			ruleCharacterChain, LevelLow,
			[][]string{{"chr"}},
		},
		{
			regexp.MustCompile(`(?:\\x[0-9a-fA-F]{2}){40}`),
			ruleHexEscapes, LevelLow,
			[][]string{{`\x`}},
		},
		{
			regexp.MustCompile(`\$\w+\s*\(\s*\$\w+\s*\(\s*\$\w+\s*\(`),
			ruleNestedCalls, LevelLow,
			[][]string{{"($", "( ", "(\t", "(\r", "(\n", "(\f"}},
		},
	}

	evalCall     = regexp.MustCompile(`(?i)\beval\s*\(`)
	phpTag       = regexp.MustCompile(`(?i)<\?php`)
	phpComment   = regexp.MustCompile(`(?s)/\*.*?\*/|(?://|#)[^\n]*`)
	phpNoEffect  = regexp.MustCompile(`(?i)<\?php|\?>|header\s*\([^;]*\)\s*;|\b(?:exit|die)\s*(?:\(\s*\))?\s*;`)
	prependedPHP = regexp.MustCompile(
		`(?im)^[ \t]*(?:php_value[ \t]+)?auto_(?:prepend|append)_file(?:[ \t]*=[ \t]*|[ \t]+)` +
			`([^\s=][^\r\n]*)`,
	)

	uploadDirectory = regexp.MustCompile(
		`/(?:wp-content/uploads|sites/[^/]+/files|uploads?|upload_files|images|img|media|fileadmin|userfiles)/`,
	)
	libraryDirectory = regexp.MustCompile(`/(?:vendor|libraries|lib|node_modules)/`)
	cacheDirectory   = regexp.MustCompile(`/(?:caches?|templates_c|compiled?|smarty|storage/framework)/`)
	codeDirectory    = regexp.MustCompile(`/(?:themes|plugins|modules|templates|components|extensions)/`)

	webshellName = regexp.MustCompile(`^(?:c99|c100|r57|wso[0-9]*|b374k|alfa(?:shell)?|indoxploit|marijuana|priv8|` +
		`0byte|mini(?:shell)?|bypass|sh3ll|cmd|webshell|leaf(?:mailer)?|wp-conflg|wp-vcd)\.ph(?:p[0-9]?|tml|ar)$`)
	shortName  = regexp.MustCompile(`^[a-z0-9]\.ph(?:p\d?|tml|ar)$`)
	hiddenName = regexp.MustCompile(`^\.(?:php[-_]cs|phpstorm|phpunit|php-version|env\b|atoum|bootstrap\.atoum)`)

	phpExtension   = regexp.MustCompile(`^\.(?:php\d*|phtml|pht|phar|phps|inc)$`)
	otherExtension = regexp.MustCompile(`\b(?:jpe?g|png|gif|ico|txt|bmp|webp|svg|html?)\b`)

	imageExtensions = []string{".jpg", ".jpeg", ".png", ".gif", ".ico", ".bmp", ".webp", ".tif", ".tiff"}
	directiveFiles  = []string{".htaccess", ".user.ini", "php.ini"}
)

func classify(name string) fileKind {
	base := strings.ToLower(path.Base(name))

	switch extension := path.Ext(base); {
	case slices.Contains(directiveFiles, base):
		return kindDirectives
	case phpExtension.MatchString(extension):
		return kindPHP
	case slices.Contains(imageExtensions, extension):
		return kindImage
	default:
		return kindOther
	}
}

func inspect(name string, kind fileKind, content []byte) []Finding {
	switch kind {
	case kindPHP:
		return append(inspectCode(name, content), inspectPlace(name, content)...)
	case kindImage:
		if match := phpTag.FindIndex(content); match != nil {
			return []Finding{{Rule: rulePHPInImage, Level: LevelHigh, Line: 0}}
		}
	case kindDirectives:
		return inspectDirectives(name, content)
	case kindOther:
	}

	return nil
}

// inspectCode applies the low rules only outside libraries, whose character tables and inflectors match them.
func inspectCode(name string, content []byte) []Finding {
	const smallScript = 3000

	var findings []Finding

	lower := bytes.ToLower(content)
	library := libraryDirectory.MatchString(name)

	for _, candidate := range signatures {
		if (library && candidate.level == LevelLow) || !containsWords(lower, candidate.words) {
			continue
		}

		if match := candidate.expression.FindIndex(content); match != nil {
			findings = append(findings, Finding{candidate.rule, candidate.level, lineOf(content, match[0])})
		}
	}

	if library {
		return findings
	}

	if match := evalCall.FindIndex(content); match != nil && hasEncodedBlock(content) {
		findings = append(findings, Finding{ruleEncodedBlock, LevelLow, lineOf(content, match[0])})
	}

	if len(content) < smallScript && bytes.Contains(lower, []byte("move_uploaded_file")) &&
		filesReference.Match(content) {
		findings = append(findings, Finding{ruleSmallUploader, LevelLow, 0})
	}

	return findings
}

// inspectPlace judges where a script is and what it is called. An empty index.php that only hides a
// directory listing belongs anywhere. Case matters except in the names of known webshells: classes live in
// directories such as Upload and in files such as H.php.
func inspectPlace(name string, content []byte) []Finding {
	if libraryDirectory.MatchString(name) || harmless(content) {
		return nil
	}

	var findings []Finding

	base := path.Base(name)
	code := codeDirectory.MatchString(name)

	switch {
	case webshellName.MatchString(strings.ToLower(base)), shortName.MatchString(base) && !code:
		findings = append(findings, Finding{ruleWebshellName, LevelLow, 0})
	case strings.HasPrefix(base, ".") && !hiddenName.MatchString(base):
		findings = append(findings, Finding{ruleHiddenPHP, LevelLow, 0})
	}

	if uploadDirectory.MatchString(name) && !code && !cacheDirectory.MatchString(name) {
		findings = append(findings, Finding{rulePHPInUploads, LevelLow, 0})
	}

	return findings
}

func harmless(content []byte) bool {
	const largestPlaceholder = 8 << 10

	return len(content) <= largestPlaceholder &&
		len(bytes.TrimSpace(phpNoEffect.ReplaceAll(phpComment.ReplaceAll(content, nil), nil))) == 0
}

// hasEncodedBlock finds an unbroken run of base64 characters, longer than the repetitions Go expressions take.
func hasEncodedBlock(content []byte) bool {
	const shortest = 3000

	run := 0

	for _, char := range content {
		switch {
		case char >= 'a' && char <= 'z',
			char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9',
			char == '+',
			char == '/':
			run++
			if run == shortest {
				return true
			}
		default:
			run = 0
		}
	}

	return false
}

// Apache joins continued lines. Keep their newlines after the complete directive so
// both checks report its first source line and later directives retain their positions.
func joinApacheLines(content []byte) []byte {
	if !bytes.Contains(content, []byte("\\")) {
		return content
	}

	joined := make([]byte, 0, len(content))
	pending := 0

	for line := range bytes.Lines(content) {
		part := bytes.TrimSuffix(line, []byte("\\\n"))
		part = bytes.TrimSuffix(part, []byte("\\\r\n"))
		joined = append(joined, part...)

		if len(part) < len(line) {
			pending++

			continue
		}

		for range pending {
			joined = append(joined, '\n')
		}

		pending = 0
	}

	return joined
}

func inspectDirectives(name string, content []byte) []Finding {
	var findings []Finding

	apache := strings.EqualFold(path.Base(name), ".htaccess")
	if apache {
		content = joinApacheLines(content)
	}

	for _, match := range prependedPHP.FindAllSubmatchIndex(content, -1) {
		text := strings.ToLower(string(content[match[2]:match[3]]))

		value := iniValue(text)
		if apache {
			value = apacheWord(text)
		}

		// The Apache module drops none even in quotes.
		if apache && value == "none" {
			continue
		}

		// Wordfence installs its firewall this way; the file itself is inspected like any other.
		if value != "" && path.Base(value) != "wordfence-waf.php" {
			findings = append(findings, Finding{rulePrependedPHP, LevelHigh, lineOf(content, match[2])})
		}
	}

	if apache {
		if line := foreignHandler(content, uploadDirectory.MatchString(name)); line > 0 {
			findings = append(findings, Finding{rulePHPHandler, LevelHigh, line})
		}
	}

	return findings
}

// apacheWord reads the first argument. Only a leading quote delimits it, and Apache accepts one left open.
func apacheWord(text string) string {
	if text[0] == '"' || text[0] == '\'' {
		word, _, _ := strings.Cut(text[1:], text[:1])

		return word
	}

	return text[:strings.IndexAny(text+" ", " \t")]
}

// iniValue joins quoted and plain segments as PHP does, up to a semicolon outside quotes. A quote left open
// may close on a later line. The words that PHP reads as empty name a file when quoted.
func iniValue(text string) string {
	plain, _, _ := strings.Cut(text, ";")

	switch strings.Trim(plain, " \t") {
	case "none", "off", "no", "false", "null":
		return ""
	}

	value, quote := make([]byte, 0, len(text)), byte(0)

	for index := range len(text) {
		char := text[index]

		switch {
		case quote == 0 && char == ';':
			return strings.Trim(string(value), " \t")
		case quote == 0 && (char == '"' || char == '\''):
			quote = char
		case quote != 0 && char == quote:
			quote = 0
		default:
			value = append(value, char)
		}
	}

	return strings.Trim(string(value), " \t")
}

// foreignHandler returns the first line that hands PHP a file without a PHP extension, or 0. In a directory
// of uploads any PHP handler counts, because nothing there should run.
func foreignHandler(content []byte, uploads bool) int {
	scope, number := "", 0

	for line := range strings.Lines(strings.ToLower(string(content))) {
		number++

		directive, arguments, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(line), "\t", " "), " ")

		switch directive {
		case "<files", "<filesmatch":
			scope = arguments
		case "</files>", "</filesmatch>":
			scope = ""
		case "addhandler", "addtype", "sethandler", "forcetype":
			fields := strings.Fields(arguments)
			if len(fields) == 0 || !strings.Contains(fields[0], "php") {
				continue
			}

			if uploads || foreignExtension(fields[1:]) || (len(fields) == 1 && foreignScope(scope)) {
				return number
			}
		}
	}

	return 0
}

func foreignExtension(extensions []string) bool {
	return slices.ContainsFunc(extensions, func(extension string) bool {
		return !phpExtension.MatchString("." + strings.Trim(extension, `."'`))
	})
}

// foreignScope judges the files of a handler set for a whole section, or for every file outside one.
func foreignScope(scope string) bool {
	return !strings.Contains(scope, "ph") || otherExtension.MatchString(scope)
}

func containsWords(lower []byte, groups [][]string) bool {
	for _, group := range groups {
		if !slices.ContainsFunc(group, func(word string) bool { return bytes.Contains(lower, []byte(word)) }) {
			return false
		}
	}

	return true
}

func lineOf(content []byte, offset int) int {
	return bytes.Count(content[:offset], []byte("\n")) + 1
}
