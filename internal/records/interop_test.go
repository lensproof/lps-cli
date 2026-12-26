package records

// The same checks against the backend's own code, both directions.
//
// Ways this can fail a user: the fixture goes stale while seal.mjs or sealed-records.mjs
// changes, and lps writes records or keys that the published script cannot open.
//
// LPS_BACKEND_SEALING is a folder holding the backend's seal.mjs and sealed-records.mjs.
// LPS_REQUIRE_DRIFT=1 turns the skip into a failure.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func backendSealing(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("LPS_BACKEND_SEALING")
	abs, _ := filepath.Abs(dir)
	_, sealErr := os.Stat(filepath.Join(abs, "seal.mjs"))
	_, openErr := os.Stat(filepath.Join(abs, "sealed-records.mjs"))
	_, nodeErr := exec.LookPath("node")
	if dir == "" || sealErr != nil || openErr != nil || nodeErr != nil {
		if os.Getenv("LPS_REQUIRE_DRIFT") == "1" {
			t.Fatal("drift check required, but LPS_BACKEND_SEALING or node is missing")
		}
		t.Skip("LPS_BACKEND_SEALING or node not available")
	}
	return abs
}

func node(t *testing.T, dir string, input any, script string) []byte {
	t.Helper()
	in, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "--input-type=module", "-e", script, dir)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	return out
}

const nodePrelude = `
import { readFileSync } from "node:fs";
import { createPrivateKey, generateKeyPairSync, createPublicKey } from "node:crypto";
import { pathToFileURL } from "node:url";
const dir = process.argv[1];
const load = (name) => import(pathToFileURL(dir + "/" + name));
const script = await load("sealed-records.mjs");
const backend = await load("seal.mjs");
const input = JSON.parse(readFileSync(0));
`

func TestScriptOpensWhatLpsSeals(t *testing.T) {
	dir := backendSealing(t)
	// The key file is one that lps wrote, and the script reads it as it reads its own.
	keyFile := filepath.Join(t.TempDir(), "records-key.pem")
	k, tr := newKey(t), newTrace(t)
	if err := k.WriteNew(keyFile); err != nil {
		t.Fatal(err)
	}
	later := newTrace(t)
	later.Key = tr.Key
	out := node(t, dir, map[string]any{"keyFile": keyFile, "first": seal(t, k, tr, true), "later": seal(t, k, later, false), "trace": tr, "orgId": org}, nodePrelude+`
const privateKey = createPrivateKey(readFileSync(input.keyFile));
const { first, later, orgId } = input;
const index = script.openIndex({ ...first, privateKey });
const photo = script.openPhoto({ ...first, privateKey });
const names = [first, later].map((record) => script.openCopy({ ...record, key: photo.key }));
const pem = createPublicKey(privateKey).export({ type: "spki", format: "pem" });
process.stdout.write(JSON.stringify({ index, key: photo.key, picture: photo.picture.toString("base64"), names,
  keyId: backend.parseSealingKey(pem).keyId, publicPem: pem,
  ids: [backend.photoIdOf(Buffer.from(photo.key, "base64"), orgId), backend.copyIdOf(Buffer.from(photo.key, "base64"), Buffer.from(names[0], "hex"))] }));
`)
	var got struct {
		Index               Index
		Key, Picture, KeyID string
		PublicPem           string
		Names, IDs          []string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Index.FingerprintModel != tr.FingerprintModel || string(got.Index.Fingerprint) != string(tr.Fingerprint) || got.Key != tr.Key || got.Picture != tr.Picture {
		t.Fatalf("the script opened something else: %s", out)
	}
	if len(got.Names) != 2 || got.Names[0] != tr.Name || got.Names[1] != later.Name {
		t.Fatal("the script opened other copy names")
	}
	first := seal(t, k, tr, true)
	if got.KeyID != k.ID() || got.PublicPem != string(k.PublicPEM()) || got.IDs[0] != first.PhotoID || got.IDs[1] != first.CopyID {
		t.Fatalf("key or ids differ from the backend's: %s", out)
	}
}

func TestLpsOpensWhatScriptKeysAndBackendSeal(t *testing.T) {
	dir := backendSealing(t)
	folder := t.TempDir()
	keyFile := filepath.Join(folder, "records-key.pem")
	cmd := exec.Command("node", filepath.Join(dir, "sealed-records.mjs"), "new-key", keyFile)
	publicPem, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	k, err := LoadKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(keyFile)
	if string(k.PublicPEM()) != string(publicPem) || !bytes.Equal(k.PrivatePEM(), written) {
		t.Fatal("lps writes this key another way than the script does")
	}
	tr := newTrace(t)
	out := node(t, dir, map[string]any{"pem": string(publicPem), "trace": tr, "orgId": org}, nodePrelude+`
const key = backend.parseSealingKey(input.pem);
process.stdout.write(JSON.stringify(backend.sealTraceRecord({ orgId: input.orgId, key, trace: input.trace, firstCopy: true })));
`)
	var r Record
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	checkOpens(t, k, r, tr)
}

func TestScriptOpensWhatRotationSealed(t *testing.T) {
	dir := backendSealing(t)
	keyFile := filepath.Join(t.TempDir(), "next-key.pem")
	from, to := newKey(t), newKey(t)
	if err := to.WriteNew(keyFile); err != nil {
		t.Fatal(err)
	}
	s, tr := Store{Dir: filepath.Join(t.TempDir(), "records")}, newTrace(t)
	must(t, s.Add(seal(t, from, tr, true)))
	rotate(t, s, from, to)
	entries, err := s.List()
	must(t, err)

	out := node(t, dir, map[string]any{"keyFile": keyFile, "photo": entries[0].Photo, "copy": entries[0].Record}, nodePrelude+`
const privateKey = createPrivateKey(readFileSync(input.keyFile));
const index = script.openIndex({ ...input.photo, privateKey });
const photo = script.openPhoto({ ...input.photo, privateKey });
const name = script.openCopy({ ...input.copy, key: photo.key });
process.stdout.write(JSON.stringify({ index, key: photo.key, picture: photo.picture.toString("base64"), name }));
`)
	var got struct {
		Index              Index
		Key, Picture, Name string
	}
	must(t, json.Unmarshal(out, &got))
	if got.Index.FingerprintModel != tr.FingerprintModel || string(got.Index.Fingerprint) != string(tr.Fingerprint) || got.Key != tr.Key || got.Picture != tr.Picture || got.Name != tr.Name {
		t.Fatalf("the script opened something else: %s", out)
	}
}
