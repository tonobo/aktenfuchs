package ingest_test

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

const umlauts = "Größe 7"

func command(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", name, err, b)
	}
}

func written(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readBack(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// protect encrypts a PDF as the options of qpdf say.
func protect(t *testing.T, data []byte, options ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	written(t, dir, "in.pdf", data)
	command(t, dir, "qpdf", slices.Concat([]string{"--allow-weak-crypto", "in.pdf", "--encrypt"}, options, []string{"--", "out.pdf"})...)
	return readBack(t, dir, "out.pdf")
}

// needs says what a PDF asks for: nothing, a password, or that nobody prints it.
func needs(t *testing.T, data []byte) string {
	t.Helper()
	dir := t.TempDir()
	written(t, dir, "a.pdf", data)
	err := exec.CommandContext(t.Context(), "qpdf", "--requires-password", filepath.Join(dir, "a.pdf")).Run() //nolint:gosec // our own file
	if err == nil {
		return "password"
	}
	if bytes.Contains(data, []byte("/Encrypt")) {
		return "restricted"
	}
	return ""
}

func withExport(o *apptest.Options) { o.Modules = append(o.Modules, export.Register) }

// exported returns the files of the ZIP that a person downloads.
func (e *env) exported(p dbtest.Person) map[string][]byte {
	e.t.Helper()
	var made struct {
		ID model.ID `json:"id"`
	}
	if status, code := e.As(p).JSON("POST", "/exports", map[string]any{"tenantId": p.Tenant, "format": "zip"}, &made); status >= 300 {
		e.t.Fatal(status, code)
	}
	e.WaitForJobs()
	resp := e.As(p).Request("GET", "/exports/"+string(made.ID)+"/volumes/1", nil, nil)
	defer func() { _ = resp.Body.Close() }()
	var b bytes.Buffer
	if _, err := b.ReadFrom(resp.Body); err != nil || resp.StatusCode != 200 {
		e.t.Fatal(resp.StatusCode, err)
	}
	z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			e.t.Fatal(err)
		}
		var c bytes.Buffer
		if _, err := c.ReadFrom(r); err != nil {
			e.t.Fatal(err)
		}
		out[f.Name] = c.Bytes()
	}
	return out
}

func (e *env) remember(p dbtest.Person, password string, more ...string) {
	e.t.Helper()
	in := map[string]any{"tenantId": p.Tenant, "label": "Lohn", "password": password}
	for i := 0; i < len(more); i += 2 {
		in[more[i]] = more[i+1]
	}
	if status, code := e.As(p).JSON("POST", "/pdf-passwords", in, nil); status != 201 {
		e.t.Fatal(status, code)
	}
}

type unlocked struct {
	Document model.DocumentDetail
	Others   int
}

func (e *env) unlock(p dbtest.Person, id model.ID, password string, remember bool) (out unlocked, status int, code string) {
	e.t.Helper()
	status, code = e.As(p).JSON("POST", "/documents/"+string(id)+"/unlock", map[string]any{"password": password, "remember": remember}, &out)
	e.WaitForJobs()
	return out, status, code
}

func fileOf(d model.DocumentDetail, role model.FileRole) (f model.DocumentFile) {
	for _, f = range d.Files {
		if f.Role == role {
			return f
		}
	}
	return model.DocumentFile{}
}

// Whatever encryption a file has: people get one that opens, and the original as
// it came beside it.
func TestProtectedPDFs(t *testing.T) {
	t.Parallel()
	plain := textPDF(letter)
	e := start(t, withExport)
	for name, c := range map[string]struct {
		options []string
		want    model.Protection
	}{
		"RC4-128":            {[]string{"geheim", "owner", "128", "--use-aes=n"}, "password"},
		"RC4-128 umlauts":    {[]string{umlauts, "owner", "128", "--use-aes=n"}, "password"},
		"RC4-128 restricted": {[]string{"", "owner", "128", "--use-aes=n", "--print=none", "--extract=n"}, "restricted"},
		"AES-128":            {[]string{"geheim", "owner", "128", "--use-aes=y"}, "password"},
		"AES-128 umlauts":    {[]string{umlauts, "owner", "128", "--use-aes=y"}, "password"},
		"AES-128 restricted": {[]string{"", "owner", "128", "--use-aes=y", "--print=none", "--extract=n"}, "restricted"},
		"AES-256":            {[]string{"geheim", "owner", "256"}, "password"},
		"AES-256 umlauts":    {[]string{umlauts, "owner", "256"}, "password"},
		"AES-256 restricted": {[]string{"", "owner", "256", "--print=none", "--extract=n"}, "restricted"},
		"owner's password":   {[]string{"nobody knows", "geheim", "256"}, "password"},
		"not protected":      {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			anna := e.User("Anna " + name)
			e.remember(anna, "geheim")
			e.remember(anna, "Gro\u0308ße 7") // as some systems type it
			data := plain
			if c.options != nil {
				data = protect(t, plain, c.options...)
			}
			d := e.add(anna, "Lohn.pdf", data)
			if d.Processing != nil || !strings.Contains(e.text(d.ID), "Stadtwerke") {
				t.Fatalf("not read: %+v", d.Processing)
			}
			if f := fileOf(d, model.FileOriginal); f.Protection != c.want {
				t.Errorf("protection %q, want %q", f.Protection, c.want)
			}
			if own := fileOf(d, model.FileArchive).Own; own != (c.want != "") {
				t.Errorf("own version: %v", own)
			}
			if !bytes.Equal(e.content(anna, d.ID, "original"), data) {
				t.Error("the original has changed")
			}
			for _, kind := range []string{"file", "archive"} {
				if got := needs(t, e.content(anna, d.ID, kind)); got != "" {
					t.Errorf("%s: %s", kind, got)
				}
			}
			files := e.exported(anna)
			main, details := 0, 0
			for path, b := range files {
				if !strings.HasSuffix(path, ".pdf") {
					continue
				}
				if strings.HasPrefix(path, "details/") {
					details++
					want := map[model.Protection]string{"password": "/original-Passwort.pdf", "restricted": "/original-gesperrt.pdf"}[c.want]
					if want == "" || !strings.HasSuffix(path, want) || !bytes.Equal(b, data) {
						t.Errorf("details have %s", path)
					}
				} else if main++; needs(t, b) != "" {
					t.Errorf("%s asks for something: %s", path, needs(t, b))
				}
			}
			if want := map[bool]int{true: 1}[c.want != ""]; main != 1 || details != want {
				t.Errorf("%d main files and %d in the details", main, details)
			}
			list := string(files["list.html"])
			if c.want == "password" != strings.Contains(list, "Original (mit Passwort)") || c.want == "" && strings.Contains(list, "Version von aktenfuchs") {
				t.Errorf("list.html: %s", list[strings.Index(list, "<ul>"):])
			}
		})
	}
}

// A signature stays valid in the original, and nothing touches a signed file
// that anybody can open.
func TestSignedPDFs(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"pdfsig", "certutil", "pk12util", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	written(t, dir, "plain.pdf", textPDF(letter))
	written(t, dir, "locked.pdf", protect(t, textPDF(letter+" Zwei."), "geheim", "owner", "256"))
	if err := os.Mkdir(filepath.Join(dir, "nss"), 0o700); err != nil {
		t.Fatal(err)
	}
	command(t, dir, "certutil", "-N", "-d", "sql:nss", "--empty-password")
	command(t, dir, "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "k.pem", "-out", "c.pem", "-days", "30", "-subj", "/CN=Example Signer")
	command(t, dir, "openssl", "pkcs12", "-export", "-inkey", "k.pem", "-in", "c.pem", "-name", "signer", "-passout", "pass:", "-out", "s.p12")
	command(t, dir, "pk12util", "-i", "s.p12", "-d", "sql:nss", "-W", "")
	command(t, dir, "certutil", "-M", "-n", "signer", "-t", "CT,C,C", "-d", "sql:nss")
	command(t, dir, "pdfsig", "-nssdir", "sql:nss", "-add-signature", "-nick", "signer", "plain.pdf", "signed.pdf")
	command(t, dir, "pdfsig", "-nssdir", "sql:nss", "-upw", "geheim", "-opw", "owner", "-add-signature", "-nick", "signer", "locked.pdf", "signed-locked.pdf")
	valid := func(data []byte, password string) bool {
		written(t, dir, "check.pdf", data)
		cmd := exec.CommandContext(t.Context(), "pdfsig", "-nssdir", "sql:nss", "-upw", password, "check.pdf")
		cmd.Dir = dir
		b, _ := cmd.CombinedOutput()
		return bytes.Contains(b, []byte("Signature is Valid"))
	}

	e := start(t)
	anna := e.User("Anna")
	e.remember(anna, "geheim")
	open, locked := readBack(t, dir, "signed.pdf"), readBack(t, dir, "signed-locked.pdf")
	d := e.add(anna, "offen.pdf", open)
	if fileOf(d, model.FileArchive).Own || !bytes.Equal(e.content(anna, d.ID, "file"), open) || !valid(e.content(anna, d.ID, "original"), "") {
		t.Errorf("a signed file was changed: %+v", d.Files)
	}
	d = e.add(anna, "zu.pdf", locked)
	if d.Processing != nil {
		t.Fatalf("%+v", d.Processing)
	}
	if !bytes.Equal(e.content(anna, d.ID, "original"), locked) || !valid(e.content(anna, d.ID, "original"), "geheim") {
		t.Error("the signature of the original is gone")
	}
	if needs(t, e.content(anna, d.ID, "file")) != "" {
		t.Error("the copy asks for a password")
	}
}

func TestUnlock(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	first := e.add(anna, "Januar.pdf", encrypted(t, textPDF(letter), umlauts))
	second := e.add(anna, "Februar.pdf", encrypted(t, textPDF(letter+" Februar."), umlauts))
	other := e.add(anna, "Bank.pdf", encrypted(t, textPDF(letter+" Bank."), "etwas anderes"))
	foreign := e.add(ben, "Ben.pdf", encrypted(t, textPDF(letter), umlauts))
	if problem(first) != "pdf_encrypted" {
		t.Fatalf("%+v", first.Processing)
	}

	if _, status, code := e.unlock(anna, first.ID, "falsch", true); status != 422 || code != "unprocessable" {
		t.Errorf("a wrong password: %d %s", status, code)
	}
	if n := e.count(`select count(*) from pdf_passwords`); n != 0 || problem(e.get(anna, first.ID)) != "pdf_encrypted" {
		t.Error("a wrong password was remembered or has changed something")
	}
	if _, status, _ := e.unlock(ben, first.ID, umlauts, false); status != 404 {
		t.Errorf("somebody else: %d", status)
	}

	out, status, code := e.unlock(anna, first.ID, umlauts, false)
	if status != 200 || out.Others != 1 || out.Document.ID != first.ID {
		t.Fatalf("%d %s %+v", status, code, out)
	}
	for _, id := range []model.ID{first.ID, second.ID} {
		d := e.get(anna, id)
		if d.Processing != nil || facts(d)["gross"] != "119.00" || fileOf(d, model.FileOriginal).Protection != "password" || !slices.ContainsFunc(d.History, func(h model.HistoryEntry) bool { return h.Action == "unlocked" }) {
			t.Errorf("%s: %+v %+v", d.Title, d.Processing, d.Files)
		}
	}
	if problem(e.get(anna, other.ID)) != "pdf_encrypted" || problem(e.get(ben, foreign.ID)) != "pdf_encrypted" {
		t.Error("opened what it does not fit, or what belongs to somebody else")
	}
	if n := e.count(`select count(*) from pdf_passwords`); n != 0 {
		t.Error("remembered without being asked")
	}
	if _, status, _ := e.unlock(anna, first.ID, umlauts, false); status != 409 {
		t.Errorf("a document that is open: %d", status)
	}

	if _, status, _ := e.unlock(anna, other.ID, "etwas anderes", true); status != 200 {
		t.Fatal(status)
	}
	if d := e.add(anna, "Bank 2.pdf", encrypted(t, textPDF(letter+" Bank 2."), "etwas anderes")); d.Processing != nil {
		t.Errorf("not remembered: %+v", d.Processing)
	}
	// No password is in the clear anywhere in the database.
	for _, table := range []string{"jobs", "audit_log", "events", "pdf_passwords", "documents", "document_ingest"} {
		if n := e.count(`select count(*) from `+table+` x where strpos(x::text, 'etwas anderes') > 0 or strpos(x::text, $1) > 0`, umlauts); n != 0 { //nolint:gosec // names from here
			t.Errorf("%s has a password", table)
		}
	}
}

// A new password in the settings works at once, not with the next sweep.
func TestNewPasswordOpensWhatWaits(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	d := e.add(anna, "Januar.pdf", encrypted(t, textPDF(letter), "geheim"))
	e.remember(anna, "geheim")
	e.WaitForJobs()
	if d = e.get(anna, d.ID); d.Processing != nil {
		t.Errorf("%+v", d.Processing)
	}
}

// Neither the locked file nor its copy goes anywhere if the document is without AI.
func TestUnlockWithoutAI(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	d := e.add(anna, "Januar.pdf", encrypted(t, textPDF(letter), "geheim"), "aiPolicy", "none")
	raw := packed(t, "aes256", "geheim", map[string][]byte{"Lohn.pdf": textPDF(letter + " Im Archiv.")})
	z := e.add(anna, "Lohn.zip", raw, "aiPolicy", "none")
	if problem(z) != "left_encrypted" {
		t.Fatalf("%+v", z.Processing)
	}
	known := e.add(anna, "Februar.pdf", textPDF(letter+" Schon da.")) // with AI, and in the next archive
	second := e.add(anna, "Zwei.zip", packed(t, "aes256", "ein anderes", map[string][]byte{"Februar.pdf": textPDF(letter + " Schon da.")}), "aiPolicy", "none")
	if _, status, code := e.unlock(anna, second.ID, "ein anderes", false); status != 200 {
		t.Fatal(status, code)
	}
	if n := e.count(`select count(*) from documents where id = $1 and ai_policy = 'none'`, known.ID); n != 1 {
		t.Error("what was there before keeps going to the AI")
	}
	e.Exec(`delete from documents where id = any ($1::uuid[])`, []model.ID{known.ID, second.ID})
	asked := len(e.fake.Requests(""))
	page, err := fakeai.ScanPDF(letter)
	if err != nil {
		t.Fatal(err)
	}
	scan := e.add(anna, "Scan.pdf", encrypted(t, page, "geheim"), "aiPolicy", "none")
	out, status, code := e.unlock(anna, d.ID, "geheim", true)
	if status != 200 || out.Others != 2 {
		t.Fatal(status, code, out.Others)
	}
	if e.count(`select count(*) from documents`) != 4 || e.count(`select count(*) from documents where ai_policy <> 'none'`) != 0 {
		t.Error("a part of the archive has other rules")
	}
	if text := e.text(scan.ID); !strings.Contains(text, "Stadtwerke") {
		t.Errorf("the scan was not read here: %q", text)
	}
	if n := len(e.fake.Requests("")) - asked; n != 0 {
		t.Errorf("%d requests to the AI", n)
	}
}

// packed makes an encrypted ZIP file.
func packed(t *testing.T, kind, password string, files map[string][]byte) []byte {
	t.Helper()
	if _, err := exec.LookPath("bsdtar"); err != nil {
		t.Skip("bsdtar is not installed")
	}
	dir := t.TempDir()
	args := []string{"-c", "-f", "out.zip", "--format", "zip", "--options", "zip:encryption=" + kind, "--passphrase", password}
	for name, b := range files {
		written(t, dir, name, b)
		args = append(args, name)
	}
	command(t, dir, "bsdtar", args...)
	return readBack(t, dir, "out.zip")
}

func TestLockedArchives(t *testing.T) {
	t.Parallel()
	const body = "Content-Type: text/plain; charset=utf-8\r\n\r\nIhre Abrechnung liegt bei.\r\n"
	for _, kind := range []string{"zipcrypt", "aes256"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			anna := e.User("Anna")
			raw := packed(t, kind, "geheim", map[string][]byte{"Lohn.pdf": textPDF(letter), "Bescheid.pdf": textPDF(letter + " Bescheid.")})
			e.mail(anna.Tenant, mixed(body, attached(t, "Januar.zip", raw)))
			if e.names() != "Post.eml" {
				t.Fatal(e.names())
			}
			id := e.named("Post.eml")
			if _, status, _ := e.unlock(anna, id, "falsch", false); status != 422 {
				t.Errorf("a wrong password: %d", status)
			}
			if _, status, code := e.unlock(anna, id, "geheim", false); status != 200 {
				t.Fatal(status, code)
			}
			d := e.get(anna, id)
			links := 0
			for _, l := range d.Links {
				if l.Kind == model.LinkDocument {
					links++
				}
			}
			if e.names() != "Bescheid.pdf|Lohn.pdf|Post.eml" || problem(d) != "" || links != 2 || strings.Contains(e.text(id), "Passwort") {
				t.Errorf("%s, %+v, %d links, text %q", e.names(), d.Processing, links, e.text(id))
			}
			if lohn := e.get(anna, e.named("Lohn.pdf")); facts(lohn)["gross"] != "119.00" || lohn.Source.Kind != model.SourceMail {
				t.Errorf("%+v", lohn)
			}
			// The next one of this sender opens by itself, and what has no locked
			// parts any more is not kept.
			e.remember(anna, "geheim")
			raw = packed(t, kind, "geheim", map[string][]byte{"Februar.pdf": textPDF(letter + " Februar.")})
			e.mail(anna.Tenant, letterWith("feb", "Und noch eine.", attached(t, "Februar.zip", raw)))
			if got := e.names(); got != "Bescheid.pdf|Februar.pdf|Lohn.pdf|Post.eml" {
				t.Error(got)
			}
		})
	}
}

func TestPasswordOfASender(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	for _, bad := range []string{"kein absender", "@", "a@b@c"} {
		if status, _ := e.As(anna).JSON("POST", "/pdf-passwords", map[string]any{"tenantId": anna.Tenant, "label": "x", "password": "y", "sender": bad}, nil); status != 422 {
			t.Errorf("%q: %d", bad, status)
		}
	}
	e.remember(anna, "geheim", "sender", "Versicherung.example")
	locked := encrypted(t, textPDF(letter), "geheim")
	e.mail(anna.Tenant, letterWith("eins", "Anbei.", attached(t, "Police.pdf", locked)))
	if d := e.get(anna, e.named("Police.pdf")); d.Processing != nil {
		t.Errorf("not opened: %+v", d.Processing)
	}
	if d := e.add(anna, "Fremd.pdf", encrypted(t, textPDF(letter+" Fremd."), "geheim")); problem(d) != "pdf_encrypted" {
		t.Error("the password of a sender was tried on another file")
	}
}

// There is nothing that opens Word and Excel files with a password, and that is
// what people read. The marks are those that LibreOffice writes.
func TestLockedOffice(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	var name []byte
	for _, b := range []byte("EncryptedPackage") {
		name = append(name, b, 0)
	}
	ole := func(at int, mark string) []byte {
		b := make([]byte, 1<<20+1000)
		copy(b, "\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1")
		copy(b[at:], mark)
		return b
	}
	for name, data := range map[string][]byte{
		"neu.xlsx":  ole(1<<20-20, string(name)),
		"alt.doc":   ole(4224, "\xEC\xA5\x01\x01\x4D\x20\x09\x04\x00\x00\xF0\x13\xBF\x00"),
		"alt.xls":   ole(512, "\x09\x08\x10\x00\x00\x06\x05\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x2F\x00"),
		"offen.odt": zipped(t, [][2]string{{"mimetype", "application/vnd.oasis.opendocument.text"}, {"META-INF/manifest.xml", "<manifest:encryption-data/>"}, {"content.xml", "x"}}),
	} {
		if items, _ := e.upload(anna, map[string]string{}, file{name, data}); items[0].Error != "office_encrypted" {
			t.Errorf("%s: %+v", name, items)
		}
	}
	if items, _ := e.upload(anna, map[string]string{}, file{"frei.doc", ole(4224, "\xEC\xA5\x01\x01\x4D\x20\x09\x04\x00\x00\xF0\x12\xBF\x00")}); items[0].Error != "" {
		t.Errorf("a file without a password: %+v", items)
	}
	e.mail(anna.Tenant, letterWith("eins", "Anbei.", attached(t, "Lohn.xlsx", ole(2048, string(name)))))
	if d := e.get(anna, e.named("Post.eml")); problem(d) != "left_office" || !strings.Contains(e.text(d.ID), "Lohn.xlsx (Office-Datei mit Passwort)") {
		t.Errorf("%+v %s", d.Processing, e.text(d.ID))
	}
	// Real files, if somebody has made some.
	for _, path := range strings.Fields(os.Getenv("AKTENFUCHS_TEST_OFFICE")) {
		data, err := os.ReadFile(path) //nolint:gosec // chosen by the person who runs the test
		if err != nil {
			t.Fatal(err)
		}
		want := "office_encrypted"
		if strings.HasPrefix(filepath.Base(path), "plain-") {
			want = ""
		}
		if items, _ := e.upload(anna, map[string]string{}, file{filepath.Base(path), data}); items[0].Error != want {
			t.Errorf("%s: %+v", path, items)
		}
	}
}

// Documents of the time before get the marker, so that the readable copy comes
// first for them, too.
func TestMarkerForOldDocuments(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.remember(anna, "geheim")
	locked := e.add(anna, "zu.pdf", encrypted(t, textPDF(letter), "geheim"))
	broken := e.add(anna, "kaputt.pdf", textPDF(letter + " Offen.")[:900])
	e.Exec(`alter table document_files disable trigger user`)
	e.Exec(`update document_files set protection = null`)
	e.Exec(`alter table document_files enable trigger user`)
	e.sweep()
	if f := fileOf(e.get(anna, locked.ID), model.FileOriginal); f.Protection != "password" {
		t.Errorf("%+v", f)
	}
	if f := fileOf(e.get(anna, broken.ID), model.FileOriginal); f.Protection != "" {
		t.Errorf("a repaired file: %+v", f)
	}
}
