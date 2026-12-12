package php

import (
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/stubbedev/maestro/internal/switches"
)

const anonymizeScript = `require $argv[1];
$anonymizer = anonymizer('/tmp/work', '/dir/bar', '/home/me');
$out = [];
foreach (json_decode($argv[2], true) as $s) {
    $out[] = anonymize($s, $anonymizer, 'me');
}
echo json_encode($out);`

func TestPregAnonymize(t *testing.T) {
	if !switches.On(switches.PHPTests) {
		t.Skip("set MAESTRO_PHP_TESTS=1 to run tools/oracle/php/preg_anonymize.php with php")
	}

	cases := []struct{ in, want string }{
		{"/dir/bar.phar/src", "/dir/bar.phar/src"},
		{"/dir/barn", "/dir/barn"},
		{"/dir/bar", "/home/user/src/project"},
		{"/dir/bar/src", "/home/user/src/project/src"},
		{"/dir/bar\n", "/dir/bar\n"},
		{"/dir/bar/a /dir/bar.phar /dir/bar", "/home/user/src/project/a /dir/bar.phar /home/user/src/project"},
		{`{^\/dir\/bar\/src}`, `{^\/home\/user\/src\/project\/src}`},
		{`{^\/dir\/bar\.phar}`, `{^\/dir\/bar\.phar}`},
		{"{^/dir/bar/}", "{^/home/user/src/project/}"},
		{"/home/me/.cache", "/home/user/.cache"},
		{"/home/meg/.cache", "/home/meg/.cache"},
		{"file:///tmp/work/composer", "file:///tmp/preg-capture-1000/composer"},
		{"/tmp/workers", "/tmp/workers"},
		{"me", "user"},
		{"/nix/store/0123456789abcdefghijklmnopqrstuv-php/bin", "/nix/store/00000000000000000000000000000000-php/bin"},
	}

	in := make([]string, len(cases))
	for i, c := range cases {
		in[i] = c.in
	}

	arg, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command("php", "-r", anonymizeScript, "../../tools/oracle/php/preg_anonymize.php", string(arg)).Output()
	if err != nil {
		t.Fatalf("php preg_anonymize.php: %v", err)
	}

	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("php preg_anonymize.php: %v: %s", err, out)
	}

	if len(got) != len(cases) {
		t.Fatalf("php preg_anonymize.php: %d results for %d cases: %s", len(got), len(cases), out)
	}

	for i, c := range cases {
		if got[i] != c.want {
			t.Errorf("anonymize(%q) = %q, want %q", c.in, got[i], c.want)
		}
	}
}
