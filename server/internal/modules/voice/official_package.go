package voice

import (
	_ "embed"
	"encoding/json"
)

// The official voice package (nwverse/persona-extensions, extensions/voice) is a port of this module pinned to a persona
// revision, published on its own release cycle (docs/assistant/voice.md "The official package and this module",
// #28665). official_package.json records the package version that carries this module's code as it is now, and a
// digest of that code: a change to the module's code or its prompts changes the digest
// (TestOfficialPackageRecordsThisCode) and must raise the version (scripts/ci/voice_package_record.py), so a port of a
// later revision is published under a later version. The record and its digest keep the published package honest to
// this module; the host no longer substitutes this module for an installed package (the official package runs its own
// program and upgrades through the market).

//go:embed official_package.json
var officialPackage []byte

// officialPackageRecord is official_package.json.
type officialPackageRecord struct {
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

func readOfficialPackage() officialPackageRecord {
	var r officialPackageRecord
	if err := json.Unmarshal(officialPackage, &r); err != nil {
		panic("voice: official_package.json: " + err.Error()) // embedded and tested: never at run time
	}
	return r
}
