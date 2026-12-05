package gui

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"os"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/crypto/ssh"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// keysState is the Security page's keys and saved sign-ins (keys.go): the
// lists as last fetched, the form open, and a private key shown once.
type keysState struct {
	mine       []localapi.LoginKey
	authorized []localapi.AuthorizedKey
	loaded     bool
	busy       bool
	// form is the form open: "" none, "generate", "import", "authorize" or
	// "pair" (a pair whose public key may connect here).
	form keyForm
	// shown is a private key shown once, until Done.
	shown *shownKey
}

// keyForm is a key form's fields while it is open. The passphrase and a
// pasted private key are cleared as the form is sent.
type keyForm struct {
	kind       string
	algo       string // "" or "ed25519" vs "ml-dsa-65" (for generate/pair)
	name       string
	text       string
	passphrase string
	// locked: the key pasted or chosen is encrypted and needs its
	// passphrase.
	locked bool
	note   string
}

// shownKey is a private key shown once, to copy or save, never kept.
type shownKey struct {
	title string
	pem   string
	file  string // the file name Save suggests
	// pair: a pair whose public key may connect here, shown on the
	// Permissions page beside the keys that can connect.
	pair bool
}

// importedKey is a private key read for the engine: its type, OpenSSH
// public line and private part (an Ed25519 seed, else PKCS#8 DER).
type importedKey struct {
	Type    string
	Public  string
	Private []byte
}

// Why a private key cannot be imported.
var (
	errKeyLocked     = errors.New("the key needs its passphrase")
	errKeyPassphrase = errors.New("the passphrase is wrong")
	errKeyType       = errors.New("the key is of a type Kyokai does not keep")
)

// PEM labels for Kyokai's post-quantum ML-DSA-65 sign-in keys.
const (
	pemMLDSA65    = "KYOKAI ML-DSA-65 PRIVATE KEY"
	pemMLDSA65Enc = "KYOKAI ENCRYPTED ML-DSA-65 PRIVATE KEY"
	pqKeyAlgoLine = "kyokai-mldsa65"
	pqKdfIter     = 600_000
)

// importKey reads an OpenSSH, PEM, or Kyokai ML-DSA-65 private key (passphrase
// "" for an unencrypted one): Ed25519, ML-DSA-65, RSA of 2048 bits or more,
// ECDSA P-256 or P-384.
// Returns: errKeyLocked, errKeyPassphrase or errKeyType, or the key.
func importKey(data []byte, passphrase string) (importedKey, error) {
	if block, _ := pem.Decode(data); block != nil && (block.Type == pemMLDSA65 || block.Type == pemMLDSA65Enc) {
		return importPQKey(block, passphrase)
	}
	var raw any
	var err error
	if passphrase == "" {
		raw, err = ssh.ParseRawPrivateKey(data)
	} else {
		raw, err = ssh.ParseRawPrivateKeyWithPassphrase(data, []byte(passphrase))
	}
	var missing *ssh.PassphraseMissingError
	switch {
	case errors.As(err, &missing):
		return importedKey{}, errKeyLocked
	case errors.Is(err, x509.IncorrectPasswordError):
		return importedKey{}, errKeyPassphrase
	case err != nil:
		return importedKey{}, err
	}
	var k importedKey
	var pub any
	switch key := raw.(type) {
	case ed25519.PrivateKey:
		k.Type, pub, k.Private = "ed25519", key.Public(), key.Seed()
	case *ed25519.PrivateKey:
		k.Type, pub, k.Private = "ed25519", key.Public(), key.Seed()
	case *rsa.PrivateKey:
		if key.N.BitLen() < 2048 {
			return importedKey{}, errKeyType
		}
		k.Type, pub = "rsa", key.Public()
	case *ecdsa.PrivateKey:
		switch key.Curve {
		case elliptic.P256():
			k.Type = "ecdsa-p256"
		case elliptic.P384():
			k.Type = "ecdsa-p384"
		default:
			return importedKey{}, errKeyType
		}
		pub = key.Public()
	default:
		return importedKey{}, errKeyType
	}
	if k.Private == nil {
		if k.Private, err = x509.MarshalPKCS8PrivateKey(raw); err != nil {
			return importedKey{}, err
		}
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return importedKey{}, err
	}
	k.Public = keyLine(sp)
	return k, nil
}

// pqPublicLine formats an ML-DSA-65 public key in Kyokai's SSH-framed line form
// ("kyokai-mldsa65 <base64(string algo || string vk)>").
func pqPublicLine(pub *mldsa65.PublicKey) (string, error) {
	raw, err := pub.MarshalBinary()
	if err != nil {
		return "", err
	}
	var blob []byte
	blob = binary.BigEndian.AppendUint32(blob, uint32(len(pqKeyAlgoLine)))
	blob = append(blob, pqKeyAlgoLine...)
	blob = binary.BigEndian.AppendUint32(blob, uint32(len(raw)))
	blob = append(blob, raw...)
	return pqKeyAlgoLine + " " + base64.StdEncoding.EncodeToString(blob), nil
}

// importPQKey decodes a plain or passphrase-encrypted Kyokai ML-DSA-65 private
// key PEM block.
func importPQKey(block *pem.Block, passphrase string) (importedKey, error) {
	var seed [mldsa65.SeedSize]byte
	switch block.Type {
	case pemMLDSA65:
		if len(block.Bytes) != mldsa65.SeedSize {
			return importedKey{}, errors.New("malformed ML-DSA-65 private key")
		}
		copy(seed[:], block.Bytes)
	case pemMLDSA65Enc:
		if passphrase == "" {
			return importedKey{}, errKeyLocked
		}
		// Layout: salt(16) || nonce(12) || aes256gcm(seed(32)) (48 bytes).
		if len(block.Bytes) != 16+12+mldsa65.SeedSize+16 {
			return importedKey{}, errors.New("malformed encrypted ML-DSA-65 private key")
		}
		salt, nonce, ct := block.Bytes[:16], block.Bytes[16:28], block.Bytes[28:]
		key, err := pbkdf2.Key(sha256.New, passphrase, salt, pqKdfIter, 32)
		if err != nil {
			return importedKey{}, err
		}
		c, err := aes.NewCipher(key)
		if err != nil {
			return importedKey{}, err
		}
		gcm, err := cipher.NewGCM(c)
		if err != nil {
			return importedKey{}, err
		}
		plain, err := gcm.Open(nil, nonce, ct, []byte(pemMLDSA65Enc))
		if err != nil {
			return importedKey{}, errKeyPassphrase
		}
		if len(plain) != mldsa65.SeedSize {
			return importedKey{}, errors.New("malformed ML-DSA-65 private key")
		}
		copy(seed[:], plain)
	default:
		return importedKey{}, errKeyType
	}
	pub, _ := mldsa65.NewKeyFromSeed(&seed)
	line, err := pqPublicLine(pub)
	if err != nil {
		return importedKey{}, err
	}
	out := make([]byte, mldsa65.SeedSize)
	copy(out, seed[:])
	return importedKey{Type: "ml-dsa-65", Public: line, Private: out}, nil
}

// newKeyPair makes an Ed25519 key pair: the key as the engine keeps it and
// the private key in OpenSSH form to take away, encrypted with passphrase
// when one is given.
func newKeyPair(comment, passphrase string) (importedKey, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return importedKey{}, "", err
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, comment)
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, comment, []byte(passphrase))
	}
	if err != nil {
		return importedKey{}, "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return importedKey{}, "", err
	}
	return importedKey{Type: "ed25519", Public: keyLine(sp), Private: priv.Seed()}, string(pem.EncodeToMemory(block)), nil
}

// newPQKeyPair makes a post-quantum ML-DSA-65 (FIPS 204) key pair for Kyokai
// sign-in: the seed as the engine keeps it and a PEM private key to take away,
// encrypted with passphrase when one is given.
func newPQKeyPair(comment, passphrase string) (importedKey, string, error) {
	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return importedKey{}, "", err
	}
	pub, _ := mldsa65.NewKeyFromSeed(&seed)
	line, err := pqPublicLine(pub)
	if err != nil {
		return importedKey{}, "", err
	}
	var block *pem.Block
	if passphrase == "" {
		block = &pem.Block{Type: pemMLDSA65, Bytes: seed[:]}
	} else {
		var salt [16]byte
		var nonce [12]byte
		if _, err := rand.Read(salt[:]); err != nil {
			return importedKey{}, "", err
		}
		if _, err := rand.Read(nonce[:]); err != nil {
			return importedKey{}, "", err
		}
		key, err := pbkdf2.Key(sha256.New, passphrase, salt[:], pqKdfIter, 32)
		if err != nil {
			return importedKey{}, "", err
		}
		c, err := aes.NewCipher(key)
		if err != nil {
			return importedKey{}, "", err
		}
		gcm, err := cipher.NewGCM(c)
		if err != nil {
			return importedKey{}, "", err
		}
		body := make([]byte, 0, len(salt)+len(nonce)+len(seed)+16)
		body = append(body, salt[:]...)
		body = append(body, nonce[:]...)
		body = gcm.Seal(body, nonce[:], seed[:], []byte(pemMLDSA65Enc))
		block = &pem.Block{Type: pemMLDSA65Enc, Bytes: body}
	}
	if comment != "" {
		block.Headers = map[string]string{"Comment": comment}
	}
	priv := make([]byte, mldsa65.SeedSize)
	copy(priv, seed[:])
	return importedKey{Type: "ml-dsa-65", Public: line, Private: priv}, string(pem.EncodeToMemory(block)), nil
}

// keyFingerprint is a public key line's SHA256 fingerprint as OpenSSH shows
// it, and its type in words; "" for a line that does not parse.
func keyFingerprint(line string) (fp, kind string) {
	if fields := strings.Fields(strings.TrimSpace(line)); len(fields) >= 2 && fields[0] == pqKeyAlgoLine {
		blob, err := base64.StdEncoding.DecodeString(fields[1])
		if err != nil || len(blob) != 4+len(pqKeyAlgoLine)+4+mldsa65.PublicKeySize {
			return "", ""
		}
		if n := binary.BigEndian.Uint32(blob[:4]); int(n) != len(pqKeyAlgoLine) || string(blob[4:4+n]) != pqKeyAlgoLine {
			return "", ""
		}
		off := 4 + len(pqKeyAlgoLine)
		if n := binary.BigEndian.Uint32(blob[off : off+4]); int(n) != mldsa65.PublicKeySize {
			return "", ""
		}
		sum := sha256.Sum256(blob)
		return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), "ML-DSA-65"
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return "", ""
	}
	kind = pub.Type()
	switch kind {
	case ssh.KeyAlgoED25519:
		kind = "Ed25519"
	case ssh.KeyAlgoRSA:
		kind = "RSA"
	case ssh.KeyAlgoECDSA256:
		kind = "ECDSA P-256"
	case ssh.KeyAlgoECDSA384:
		kind = "ECDSA P-384"
	}
	return ssh.FingerprintSHA256(pub), kind
}

// keysSettings are the Security & privacy page's keys: this device's keys
// and what is saved for other devices (the keys that can connect to it are
// in Access, among the ways to sign in).
func (a *App) keysSettings(c *ui.Context) {
	a.mu.Lock()
	k := a.keys
	a.mu.Unlock()
	if !k.loaded && !k.busy {
		a.loadKeys()
	}
	a.myKeys(c, k)
	a.savedKeys(c)
}

// loadKeys fetches this device's keys and the keys that can connect to it.
func (a *App) loadKeys() {
	a.mu.Lock()
	a.keys.busy = true
	a.mu.Unlock()
	go func() {
		mine, err1 := a.requestWith(localapi.Request{Type: localapi.RequestKeysList})
		auth, err2 := a.requestWith(localapi.Request{Type: localapi.RequestAuthorizedList})
		a.update(func() {
			a.keys.busy, a.keys.loaded = false, true
			if err1 == nil {
				a.keys.mine = mine.Keys
			}
			if err2 == nil {
				a.keys.authorized = auth.Authorized
			}
		})
	}()
}

// keyRow is one key's row: its name, type and fingerprint, Copy public key
// and Remove.
func (a *App) keyRow(c *ui.Context, r *rows, key, name, public string, busy bool, remove func()) {
	fp, kind := keyFingerprint(public)
	r.row(c, key, tile(navPermissions), setting{title: name, about: kind + " · " + fp}, func() {
		a.keyActions(c, key, name, public, busy, remove)
	})
}

// keyActions are a key's Copy public key and Remove (which asks first).
func (a *App) keyActions(c *ui.Context, key, name, public string, busy bool, remove func()) {
	if ui.Button(c.Key(key+"-copy"), L.KeysCopyPublic()).Clicked() {
		a.copyText(public)
		a.update(func() { a.setToast(L.Copied(), false) })
	}
	if ui.Button(c.Key(key+"-rm"), L.ActionRemove()).Disabled(busy).Clicked() {
		go func() {
			if a.confirm(L.KeysRemoveConfirm(name), L.ActionRemove()) {
				remove()
			}
		}()
	}
}

// myKeys is "Your keys": the keys this device signs in with, to other
// Kyokai devices (Ed25519) and to SSH servers, Generate and Import beside
// the title, and a private key just made, shown once.
func (a *App) myKeys(c *ui.Context, k keysState) {
	t := c.Theme()
	forming := k.form.kind == "generate" || k.form.kind == "import"
	aside := func() {
		if ui.Button(c.Key("key-gen"), L.KeysGenerate()).Disabled(k.busy || forming).Clicked() {
			a.openKeyForm("generate")
		}
		if ui.Button(c.Key("key-import"), L.KeysImport()).Disabled(k.busy || forming).Clicked() {
			a.openKeyForm("import")
		}
	}
	a.section(c, "my-keys", L.KeysMineTitle(), aside, func(r *rows) {
		if k.shown != nil && !k.shown.pair {
			r.block(c, "shown-key", func() { a.shownKey(c, *k.shown) })
		}
		if k.loaded && len(k.mine) == 0 && !forming {
			r.block(c, "keys-none", func() { ui.Text(c, L.KeysMineHint()).FontSize(sizeSmall).TextColor(t.TextMuted) })
		}
		for _, key := range k.mine {
			id := key.ID
			a.keyRow(c, r, "key-"+id, key.Name, key.Public, k.busy, func() {
				a.keysCommand(localapi.Request{Type: localapi.RequestKeysRemove, LoginKey: &localapi.LoginKey{ID: id}}, "")
			})
		}
		if forming {
			r.block(c, "key-form", func() { a.keyForm(c, k) })
		}
	})
}

// openKeyForm opens a key form, closing any other.
func (a *App) openKeyForm(kind string) {
	algo := "ed25519"
	if kind == "pair" {
		algo = "ml-dsa-65"
	}
	a.mu.Lock()
	a.keys.form = keyForm{kind: kind, algo: algo}
	a.mu.Unlock()
}

// keyForm is the key form open: a name, then for Import a private key
// (pasted or from a file) and its passphrase when it has one, for Add a
// public key line or .pub file, and for the generators an algorithm choice
// (ML-DSA-65 post-quantum or Ed25519) and optional passphrase for the private
// key shown once.
func (a *App) keyForm(c *ui.Context, k keysState) {
	t := c.Theme()
	f := k.form
	edit := func(e ui.Element) {
		if e.Changed() {
			a.mu.Lock()
			a.keys.form = f
			a.mu.Unlock()
		}
	}
	ui.Column(c.Key("key-form")).Gap(8).FillWidth().Children(func() {
		edit(ui.TextInput(c.Key("key-name"), &f.name).Placeholder(L.KeysName()).Label(L.KeysName()).FillWidth())
		if f.kind == "generate" || f.kind == "pair" {
			choice := 0
			if f.algo == "ml-dsa-65" {
				choice = 1
			}
			ui.Row(c).Gap(gap).AlignItems(ui.Center).FillWidth().Children(func() {
				ui.Text(c, L.KeysAlgoLabel()).FontSize(sizeSmall).TextColor(t.TextMuted).Grow(1)
				if ui.Segmented(c.Key("key-algo"), &choice, L.KeysAlgoEd25519(), L.KeysAlgoPQ()).Changed() {
					if choice == 1 {
						f.algo = "ml-dsa-65"
					} else {
						f.algo = "ed25519"
					}
					a.mu.Lock()
					a.keys.form = f
					a.mu.Unlock()
				}
			})
		}
		switch f.kind {
		case "import", "authorize":
			hint := L.KeysPastePrivate()
			if f.kind == "authorize" {
				hint = L.KeysPastePublic()
			}
			ui.Row(c).Gap(gap).AlignItems(ui.Center).FillWidth().Children(func() {
				ui.Text(c, hint).FontSize(sizeSmall).TextColor(t.TextMuted).Grow(1)
				if ui.Button(c.Key("key-file"), L.KeysChooseFile()).Clicked() {
					a.chooseKeyFile(f.kind == "authorize")
				}
			})
			edit(ui.TextArea(c.Key("key-text"), &f.text).FillWidth().MinHeight(inputAreaH).FontFeatures("tnum"))
		}
		if f.kind != "authorize" && (f.kind != "import" || f.locked) {
			label := L.KeysPassphraseOptional()
			if f.kind == "import" {
				label = L.KeysPassphrase()
			}
			edit(ui.TextInput(c.Key("key-pass"), &f.passphrase).Password().Placeholder(label).Label(label).FillWidth())
		}
		if f.note != "" {
			ui.Text(c, f.note).FontSize(sizeSmall).TextColor(textTone(t, t.Danger))
		}
		ui.Row(c).Gap(gap).Children(func() {
			ui.Row(c).Grow(1)
			if ui.Button(c.Key("key-cancel"), L.ActionCancel()).Clicked() {
				a.openKeyForm("")
			}
			label := map[string]string{"generate": L.KeysGenerate(), "import": L.KeysImport(), "authorize": L.KeysAuthorize(), "pair": L.KeysPair()}[f.kind]
			if ui.PrimaryButton(c.Key("key-go"), label).Disabled(k.busy || (f.kind == "import" || f.kind == "authorize") && strings.TrimSpace(f.text) == "").Clicked() {
				// Making a key pair or opening a locked one takes up to a
				// second (bcrypt): off the main thread, the form busy meanwhile.
				a.mu.Lock()
				a.keys.busy = true
				a.mu.Unlock()
				go a.submitKeyForm(f)
			}
		})
	})
}

// chooseKeyFile reads a key file into the form open (a dialog: off the main
// thread).
func (a *App) chooseKeyFile(public bool) {
	go func() {
		var filters []mygo.FileFilter // a private key's file has no extension
		if public {
			filters = []mygo.FileFilter{{Name: L.KeysFileFilter(), Extensions: []string{"pub"}}}
		}
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: L.KeysChooseFile(), Filters: filters, ShowHiddenFiles: true})
		if err != nil || len(paths) == 0 {
			return
		}
		data, err := os.ReadFile(paths[0])
		a.update(func() {
			if err != nil || len(data) > 64<<10 {
				a.keys.form.note = L.KeysUnreadable()
				return
			}
			a.keys.form.text = string(data)
			if a.keys.form.name == "" {
				a.keys.form.name = strings.TrimSuffix(baseName(paths[0]), ".pub")
			}
		})
	}()
}

// baseName is a path's last element, by either separator.
func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// submitKeyForm runs the form: generates or imports a key for this device,
// or authorizes a public key (or a new pair's) to connect here.
// Side effects: the engine keeps the key; a generated private key shows
// once; the form's secrets are cleared.
// Notes: runs off the main thread (bcrypt takes up to a second); the
// caller set keys.busy, which the result clears.
func (a *App) submitKeyForm(f keyForm) {
	name := strings.TrimSpace(f.name)
	if name == "" {
		name = L.KeysDefaultName()
	}
	a.mu.Lock()
	a.keys.form.passphrase, a.keys.form.note = "", ""
	if f.kind == "import" {
		a.keys.form.text = ""
	}
	a.mu.Unlock()
	fail := func(note string) {
		a.update(func() {
			a.keys.busy = false
			a.keys.form = f
			a.keys.form.passphrase, a.keys.form.note = "", note
			if f.kind == "import" {
				a.keys.form.text = f.text
			}
		})
	}
	switch f.kind {
	case "generate", "pair":
		var (
			key        importedKey
			privatePEM string
			err        error
			file       = "id_ed25519"
		)
		if f.algo == "ml-dsa-65" {
			key, privatePEM, err = newPQKeyPair(name, f.passphrase)
			file = "id_kyokai_mldsa65"
		} else {
			key, privatePEM, err = newKeyPair(name, f.passphrase)
		}
		if err != nil {
			fail(L.KeysFailed())
			return
		}
		shown := &shownKey{title: L.KeysShownOnce(name), pem: privatePEM, file: file}
		if f.kind == "pair" {
			shown.pair = true
			a.keysCommand(localapi.Request{Type: localapi.RequestAuthorizedAdd, Authorized: &localapi.AuthorizedKey{Name: name, Public: key.Public}}, "", shown)
			return
		}
		seed := base64.StdEncoding.EncodeToString(key.Private)
		a.keysCommand(localapi.Request{Type: localapi.RequestKeysAdd, LoginKey: &localapi.LoginKey{Name: name, Type: key.Type, Public: key.Public, Private: &seed}}, "", shown)
	case "import":
		key, err := importKey([]byte(f.text), f.passphrase)
		switch {
		case errors.Is(err, errKeyLocked):
			f.locked = true
			fail("")
			return
		case errors.Is(err, errKeyPassphrase):
			fail(L.KeysWrongPassphrase())
			return
		case errors.Is(err, errKeyType):
			fail(L.KeysUnsupported())
			return
		case err != nil:
			fail(L.KeysUnreadable())
			return
		}
		private := base64.StdEncoding.EncodeToString(key.Private)
		a.keysCommand(localapi.Request{Type: localapi.RequestKeysAdd, LoginKey: &localapi.LoginKey{Name: name, Type: key.Type, Public: key.Public, Private: &private}}, L.KeysImported())
	case "authorize":
		line := strings.TrimSpace(f.text)
		if fp, _ := keyFingerprint(line); fp == "" {
			fail(L.KeysUnreadable())
			return
		}
		if strings.TrimSpace(f.name) == "" {
			if _, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil && comment != "" {
				name = comment
			} else if fields := strings.Fields(line); len(fields) >= 3 && fields[0] == pqKeyAlgoLine {
				name = strings.Join(fields[2:], " ")
			}
		}
		a.keysCommand(localapi.Request{Type: localapi.RequestAuthorizedAdd, Authorized: &localapi.AuthorizedKey{Name: name, Public: line}}, L.KeysAuthorized())
	}
}

// keysCommand sends a key request, then fetches the lists again; done is a
// toast for success, and shown a private key to show once after it.
func (a *App) keysCommand(req localapi.Request, done string, shown ...*shownKey) {
	a.mu.Lock()
	a.keys.busy = true
	a.mu.Unlock()
	go func() {
		_, err := a.requestWith(req)
		a.update(func() {
			a.keys.busy, a.keys.loaded = false, false
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			default:
				a.keys.form = keyForm{}
				if len(shown) > 0 {
					a.keys.shown = shown[0]
				}
				if done != "" {
					a.setToast(done, false)
				}
			}
		})
	}()
}

// shownKey shows a private key once (in a block of its list), to copy or
// save to a file, with Done, after which it is gone.
func (a *App) shownKey(c *ui.Context, k shownKey) {
	t := c.Theme()
	ui.Column(c.Key("shown-key-body")).FillWidth().Gap(8).Padding(12).Radius(10).Border(2, t.Accent).Children(func() {
		ui.Text(c, k.title).Bold()
		ui.Text(c, L.KeysShownHint()).FontSize(sizeSmall).TextColor(textTone(t, t.Warning))
		ui.Text(c, k.pem).FontSize(sizeSmall).FontFeatures("tnum").Selectable()
		ui.Row(c).Gap(gap).Children(func() {
			if ui.Button(c.Key("shown-copy"), L.ActionCopy()).Clicked() {
				a.copyText(k.pem)
				a.update(func() { a.setToast(L.Copied(), false) })
			}
			if ui.Button(c.Key("shown-save"), L.KeysSave()).Clicked() {
				go a.saveKeyFile(k)
			}
			ui.Row(c).Grow(1)
			if ui.PrimaryButton(c.Key("shown-done"), L.KeysDone()).Clicked() {
				a.mu.Lock()
				a.keys.shown = nil
				a.mu.Unlock()
			}
		})
	})
}

// saveKeyFile writes a private key shown once to a file the person chooses,
// readable by them alone. Notes: a dialog: call off the main thread.
func (a *App) saveKeyFile(k shownKey) {
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Title: L.KeysSave(), DefaultPath: k.file})
	if err != nil || path == "" {
		return
	}
	err = os.WriteFile(path, []byte(k.pem), 0o600)
	a.update(func() {
		if err != nil {
			a.setToast(L.KeysSaveFailed(), true)
		} else {
			a.setToast(L.KeysSaved(), false)
		}
	})
}

// savedFlags are the sign-ins a device keeps, in the order the chips show:
// the name the forget request takes and the chip's words.
func savedFlags(s localapi.Saved) [][2]string {
	var out [][2]string
	for _, f := range []struct {
		on         bool
		name, text string
	}{
		{s.Password, "password", L.SavedPassword()}, {s.Key, "key", L.SavedKey()},
		{s.SSH, serviceSSH, L.ServiceSSH()}, {s.RDP, serviceRDP, L.ServiceRDP()}, {s.VNC, serviceVNC, L.ServiceVNC()},
	} {
		if f.on {
			out = append(out, [2]string{f.name, f.text})
		}
	}
	return out
}

// savedKeys is "Saved passwords and keys": per device, a chip for each
// sign-in kept for it (flags only, never a secret), each with Forget, and
// Forget all.
func (a *App) savedKeys(c *ui.Context) {
	t := c.Theme()
	a.mu.Lock()
	var recent []localapi.RecentDevice
	if a.status != nil {
		recent = a.status.Recent
	}
	prefs := a.prefs
	a.mu.Unlock()
	a.section(c, "saved", L.SavedTitle(), nil, func(r *rows) {
		listed := false
		for _, rd := range recent {
			flags := savedFlags(rd.Saved)
			if rd.SavedPassword && !rd.Saved.Password {
				flags = append([][2]string{{"password", L.SavedPassword()}}, flags...)
			}
			if len(flags) == 0 {
				continue
			}
			listed = true
			device := rd.DeviceID
			about := prefs.named(device, rd.About)
			r.row(c, "saved-"+device, avatarLead(about), setting{title: deviceTitle(about, device)}, func() {
				ui.Row(c).Wrap().Gap(6).Children(func() {
					for _, f := range flags {
						savedChip(c, "saved-"+device+"-"+f[0], f[1], func() { a.forgetSaved(device, f[0]) })
					}
				})
				if ui.Button(c.Key("saved-all-"+device), L.SavedForgetAll()).Clicked() {
					a.forgetSaved(device, "")
				}
			})
		}
		if !listed {
			r.block(c, "saved-none", func() { ui.Text(c, L.SavedHint()).FontSize(sizeSmall).TextColor(t.TextMuted) })
		}
	})
}

// savedChip is a saved sign-in's chip: its name and × to forget it.
func savedChip(c *ui.Context, key, text string, forget func()) {
	t := c.Theme()
	ui.Row(c.Key(key)).Gap(2).AlignItems(ui.Center).Padding(2, 4, 2, 10).Radius(chipRadius).Background(t.Accent.Alpha(0.12)).Children(func() {
		ui.Text(c, text).FontSize(sizeSmall)
		if forget == nil {
			return
		}
		label := L.SavedForget(text)
		x := ui.ButtonBase(c.Key(key+"-x")).Padding(1, 6).Radius(4).Label(label).Tooltip(label)
		x.Children(func() { ui.Text(c, "×").FontSize(sizeSmall).TextColor(t.TextMuted) })
		if x.Clicked() {
			forget()
		}
	})
}

// forgetSaved forgets one sign-in kept for a device ("password", "key",
// "ssh", "rdp", "vnc"), or all of them ("").
func (a *App) forgetSaved(device, what string) {
	req := localapi.Request{Type: localapi.RequestCredentialsForget, DeviceID: device, Service: what}
	if what == "" {
		req = localapi.Request{Type: localapi.RequestForgetPassword, DeviceID: device}
	}
	go func() {
		_, err := a.requestWith(req)
		a.update(func() {
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			default:
				a.setToast(L.SavedForgotten(), false)
			}
		})
	}()
}
