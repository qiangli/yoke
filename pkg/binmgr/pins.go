package binmgr

import (
	"os"
	"strings"
)

// Pinned digests move the supply-chain trust root OFF the downloaded release and
// INTO this repository's reviewed git history.
//
// The problem they solve: binmgr resolves a tool's expected checksum from the
// SAME GitHub release (or mirror) it downloads the artifact from — a `.sha256`
// sidecar, a checksums list, an `.md5`. That is trust-on-first-use: an attacker
// who can alter the release (a compromised publisher account or CI, a tampered
// mirror) rewrites the artifact AND its sidecar together, and the checksum
// verification then passes against the attacker's own digest. Checking a
// download against a number the same server just handed you proves only that the
// bytes arrived intact, not that they are the bytes we intended.
//
// A pin breaks that loop. When (name, version, platform) is pinned here, Ensure
// verifies the downloaded bytes against THIS digest and ignores whatever the
// release claimed. To change what a pinned tool resolves to, someone edits this
// file and it goes through code review — the same trust path as the rest of the
// binary. A fully compromised upstream release is then caught, not trusted.
//
// A pin is only meaningful for a PINNED version. A tool that tracks "latest"
// (its release tag changes over time) cannot be pinned by digest — there is no
// stable artifact to pin — so those keep the resolve-from-release path and its
// residual TOFU exposure. Most tools here use a fixed version constant and can
// (and eventually should) be pinned.
//
// Key format: "<name>@<version>/<goos>/<goarch>", e.g.
//
//	"go@1.27.2/linux/amd64". Value: the lowercase hex sha256 of the exact
//
// artifact binmgr downloads (the raw binary or the archive — the file as a
// whole, matching what download() hashes).
//
// How to add one: install the tool once on a trusted machine with networking
// you trust, take the sha256 of the cached download, confirm it against the
// vendor's own signed checksums out of band, and commit the entry. The registry
// is intentionally allowed to be sparse — an absent pin is not an error, it just
// means that tool still resolves its checksum from the release.
var pinnedDigests = map[string]string{
	// Bashy-built DKS runtime releases: raw Linux executables checked against
	// GitHub asset digests and signed SHA256SUMS. Every asset and manifest
	// passed VerifySignedBlob with the exact tag workflow identity.
	"containerd-shim-runc-v2@" + K3sVersion + "/linux/amd64":  "7cd49d3ca9d2184bddd09b02107a8f39868d725a4934f731b9a6c1bfe0e0dc2f",
	"containerd-shim-runc-v2@" + K3sVersion + "/linux/arm64":  "a652401b0b93ffb7dfe1d052de1349b9423fe68f3495dea6b97812af940f8b72",
	"k3s@" + K3sVersion + "/linux/amd64":                      "a9177bcda5107c19640b65ea7f86155f91083ba28ce422a27e8cecc0e5acb601",
	"k3s@" + K3sVersion + "/linux/arm64":                      "d9107d64331b90f629563b11048f49bdd0936e644289ea4b1d7b9ff605783341",
	"runc@" + RuncVersion + "/linux/amd64":                    "085796207f40b58d8372ab0d28a564de6f8ffdccbbc4e6fd86204321c2cc6e72",
	"runc@" + RuncVersion + "/linux/arm64":                    "bb737d7eb9fe51fb28ad167569d621c9339e65220a3fd34b78db26ea72b52413",
	"cni-bandwidth@" + CNIPluginsVersion + "/linux/amd64":     "1df99b14b72d22de9cfc7a4812ab3c3ce0153aab5d2489399d2c442bfac71616",
	"cni-bandwidth@" + CNIPluginsVersion + "/linux/arm64":     "d276d049a4a95c23308f81ef22509fb24cc2c8d5fa67632ffddc7ca05d2691a1",
	"cni-bridge@" + CNIPluginsVersion + "/linux/amd64":        "5c75f37248c06b9154a6f90a808f4808dfdc7c906cad48cb0f6fdffc3b4c1b2a",
	"cni-bridge@" + CNIPluginsVersion + "/linux/arm64":        "9bb3b793af25a1010062676dcb4e7da470a891ed7536e5d87e2d29cf1f9b8bab",
	"cni-firewall@" + CNIPluginsVersion + "/linux/amd64":      "84104764c7e1aad3d82d2ca42d5ca067a0b4465d94f98cc29feed4f697f9cc0e",
	"cni-firewall@" + CNIPluginsVersion + "/linux/arm64":      "0ccf36f45eaa523c19fbc699d5821d0c14b19ca4b4fa8b4c38f9900b906c5e0e",
	"cni-host-local@" + CNIPluginsVersion + "/linux/amd64":    "f5356c1b7d52c878e23d6dc8e09baa82b48acf6f203e5b1be76934a7237de5fa",
	"cni-host-local@" + CNIPluginsVersion + "/linux/arm64":    "284a1d79a90803e55f3488efaca4213694a7feea42d55b75a9c723eb927fa747",
	"cni-loopback@" + CNIPluginsVersion + "/linux/amd64":      "08e83ffa8e9f1353bf2b75633ab2eb495e3502e4bf81430cf230760725fd71d6",
	"cni-loopback@" + CNIPluginsVersion + "/linux/arm64":      "4a397b50ebb16102cbbd738795c2783d059bf96fee5eb9c8ad64f31cc5f500ae",
	"cni-portmap@" + CNIPluginsVersion + "/linux/amd64":       "0dc7520436a6ce3c9350dd2d676af1d193a27ca402ca951895c7530a47d7b476",
	"cni-portmap@" + CNIPluginsVersion + "/linux/arm64":       "b01e3b62e45411c1ff8a36f9459b993fca5d48ec77e2bc1993f699c4e5bf96f8",
	"metrics-server@" + MetricsServerVersion + "/linux/amd64": "160daff84a3698f0f893cbd069def3f262f6e23af1c944ea0f824155230477b4",
	"metrics-server@" + MetricsServerVersion + "/linux/arm64": "354c3602eb28b18cbacf945e0139b835be0eff5add499e96eb7e4abf1e10ffd7",
	"tailscale@" + TailscaleVersion + "/linux/amd64":          "3f1686abb2ee5959d8f585d732aa8105b2c2743e5d3f8d01ebc0463701e9c7ac",
	"tailscale@" + TailscaleVersion + "/linux/arm64":          "cd0c15d6b928f501d63bb4d0bf54d860f7c70cc471000ec5f938779705856632",
	"tailscaled@" + TailscaleVersion + "/linux/amd64":         "00c8b14c207a25b1da1800b2e9d7d5c28c4e04316015093afceba6539e0e572b",
	"tailscaled@" + TailscaleVersion + "/linux/arm64":         "77ab68d93d5631b97857cceecbd3edbd98c34c93044d69d10e312cf0eba53875",
	"coredns@" + CoreDNSVersion + "/linux/amd64":              "71013af0b33bfe8c42cd2b9d3306b33591f8ad16aad753682bd826a8f4a8b8f2",
	"coredns@" + CoreDNSVersion + "/linux/arm64":              "b31eb70c554a51b73b0823455380d0166fb38263c617473cdbed76ee1cbd6094",
	"pause@" + PauseVersion + "/linux/amd64":                  "e0db620d991ed72fbe10754490afd937fe6fc266ecf23902253b45c03b8f976a",
	"pause@" + PauseVersion + "/linux/arm64":                  "02adfa63a51ad82bcd839af49c066e53277507163e1b396a96746f3a59bd1a0b",

	// prima.cpp bashy-build.yml tag bashy-bashy-prima-0.1.2-13 (hosted run
	// 38486571631, green on all five platforms). Each raw asset matches the
	// release's signed SHA256SUMS; per-asset bundles verified against the
	// exact tag workflow identity and GitHub Actions OIDC issuer. The CLI
	// and server are pinned per platform; libomp.dll is the Windows OpenMP
	// runtime the executables load, installed beside them.
	"prima@bashy-bashy-prima-0.1.2-13/darwin/amd64":  "d6fe35e0a331ea2b17aaf941ed9bb367e55d27e08bb8ea189945a253f0c1567b",
	"prima@bashy-bashy-prima-0.1.2-13/darwin/arm64":  "43df85cb7d1622a62ff7f6d12d6d844dec8b98650ed323f315c689c9f2b88d9c",
	"prima@bashy-bashy-prima-0.1.2-13/linux/amd64":   "d8870b8c06c956b450400c1d15e26cb10582a0fb4cc0874decf8ef1d03eb3f71",
	"prima@bashy-bashy-prima-0.1.2-13/linux/arm64":   "7e4e70b6e2121691b6e51ecd23ed4c3792f39472c0a2a4119e58e165d12432b3",
	"prima@bashy-bashy-prima-0.1.2-13/windows/amd64": "61d4b38df22ea014f65cb919cce0acb17f1c2f440ba7ebc528133113a6f040b8",

	"prima-server@bashy-bashy-prima-0.1.2-13/darwin/amd64":  "e08abb2b162edbf46ecd3d7cd783bd2bed827bd8ae9a59c6225620c552fc4442",
	"prima-server@bashy-bashy-prima-0.1.2-13/darwin/arm64":  "c62b848bf5309b4e16931942c0ad3715932425c6f2bc3a103ea7ba1c778a9707",
	"prima-server@bashy-bashy-prima-0.1.2-13/linux/amd64":   "ac8afd44b8e09105390fe5cbab2babf4aed053f59cef26e7913f7ef3d5122a22",
	"prima-server@bashy-bashy-prima-0.1.2-13/linux/arm64":   "745504f75f1fd98f9c22e719232d8b62daf13bc102f95706f39dfca35055251c",
	"prima-server@bashy-bashy-prima-0.1.2-13/windows/amd64": "99163f5b9900fa4b1dae87492b5e059278e8d56f4b26d2a687ebf19304b09525",

	"prima-libomp@bashy-bashy-prima-0.1.2-13/windows/amd64": "bc3880baa3d7770c3b598dd709a01fb54540a99139a526cb503764e6d6520a06",

	// binmgr.CosignTool (CosignVersion v3.1.1) — the pinned Sigstore verifier.
	// Each digest matched three ways: GitHub's published asset digest, the
	// release's own cosign_checksums.txt, and an independent download + sha256.
	"cosign@v3.1.1/darwin/amd64":  "14d2678dfbfde18798151e86fbd91ebdadbb7424b18412a42a155dd8a2df4c7a",
	"cosign@v3.1.1/darwin/arm64":  "94b42a9e697be95675f6160ab031a9a5f1ec1e646d6f648d7b2f5cd59ececbc5",
	"cosign@v3.1.1/linux/amd64":   "ae1ecd212663f3693ad9edf8b1a183900c9a52d3155ba6e354237f9a0f6463fc",
	"cosign@v3.1.1/linux/arm64":   "2ec865872e331c32fd12b08dae15332d3f92c0aa029219589684a4903ca85d11",
	"cosign@v3.1.1/windows/amd64": "9d2c026e667bfd979fa7ba1cab8c4b24d2e73f336ec2d57f7fc72c7e73e5b4b6",

	// gotoolchain.DefaultVersion — official go.dev archives, digest confirmed
	// by an independent download + sha256 of the artifact itself.
	// go@1.27.5 — official go.dev/dl/?mode=json&include=all checksums.
	// darwin/arm64 cross-checked against a separate archive download (S990.2).
	"go@1.27.5/darwin/amd64":  "830cfc7aa9cac957f03908131bee2a0e0e5d5b22f1596e2b5dcdd8740e1ee597",
	"go@1.27.5/darwin/arm64":  "fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0",
	"go@1.27.5/linux/amd64":   "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91",
	"go@1.27.5/linux/arm64":   "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb",
	"go@1.27.5/windows/amd64": "d32fac0b088b92c35df5c230fd5e8a71f3b68c5196c5c53dd349cbcb989e1847",
	"go@1.27.5/windows/arm64": "b7e41817ec8dac63a69df507c489b0ea4d958e7fd14fd16e2cf3656b14abf2ef",

	"witr@v0.3.3/darwin/amd64":  "39934f6a8d6a0413c52324ccdbd3a0867371785b6c066005ea063a78279487ef",
	"witr@v0.3.3/darwin/arm64":  "d05b51825604d608da8757e549a1f5322549a350f8336c593429f3f2cd507927",
	"witr@v0.3.3/linux/amd64":   "08fc46e3f80a374476f71d0d6e6579477cd98c6df5cc59d98224adf948f5ebf5",
	"witr@v0.3.3/linux/arm64":   "dca2be6cf56a5274de0a036b83345d055b8e94f7f4fd23dc54dd102d7669e2d8",
	"witr@v0.3.3/windows/amd64": "1ae95a354fa7f767828ad7942497f3801e5299f8afad5844ec6d1819703a6b28",
	"witr@v0.3.3/windows/arm64": "e644a1e152437a0aff93c672660b363de690361ca90f35a792f88b361ca569e4",
	"witr@v0.3.3/freebsd/amd64": "0fcc966fc8adbdf901174c96901e15f4b202e8925bc2ce6d20daf11b9f12305c",
	"witr@v0.3.3/freebsd/arm64": "41ec530a07062797d3143a286c2d094643a3c4b7f1c2171bee81e6e0345b17f1",

	// doctl@v1.179.0 — official digitalocean/doctl release checksums
	"doctl@v1.179.0/darwin/amd64":  "be0f7c01635a290cc99fb81e73dd1968cec28e24a1609c68fd30df012e2e8312",
	"doctl@v1.179.0/darwin/arm64":  "a3ac281a5685a73c28047b73e846228b1fcf1c402491512ba68772396344e48d",
	"doctl@v1.179.0/linux/amd64":   "2871f12bde6defbeb1bb3ccaeb260b2b0328118fa16e2294065c7c74efb2a58a",
	"doctl@v1.179.0/linux/arm64":   "d1d452e0e631ea5998c11f621732afcab4955a5ae05e9ae75e0e7039377f7923",
	"doctl@v1.179.0/windows/amd64": "107d12d884d46962f0838c864f08bc06d3e9e8e5329d2eea5466fca05d5aae19",
	"doctl@v1.179.0/windows/arm64": "0e072dd2df5aadd4d899781e21fb5a46d0b057dcef1161a27f458e7d58a2f9ac",

	// rg@15.1.0 — official BurntSushi/ripgrep release sha256 sidecars
	"rg@15.1.0/darwin/amd64":  "64811cb24e77cac3057d6c40b63ac9becf9082eedd54ca411b475b755d334882",
	"rg@15.1.0/darwin/arm64":  "378e973289176ca0c6054054ee7f631a065874a352bf43f0fa60ef079b6ba715",
	"rg@15.1.0/linux/amd64":   "1c9297be4a084eea7ecaedf93eb03d058d6faae29bbc57ecdaf5063921491599",
	"rg@15.1.0/linux/arm64":   "2b661c6ef508e902f388e9098d9c4c5aca72c87b55922d94abdba830b4dc885e",
	"rg@15.1.0/windows/amd64": "124510b94b6baa3380d051fdf4650eaa80a302c876d611e9dba0b2e18d87493a",
	"rg@15.1.0/windows/arm64": "00d931fb5237c9696ca49308818edb76d8eb6fc132761cb2a1bd616b2df02f8e",

	// tofu@v1.13.1 — official opentofu/opentofu release tofu_1.13.1_SHA256SUMS
	"tofu@v1.13.1/darwin/amd64":  "a73720443ba38712d7d96dc1e857add02c15a790919c653ad07492e9952f8c27",
	"tofu@v1.13.1/darwin/arm64":  "be78f659f04ef06a9dbd9b3934d46af95d787a3aa38396d459dea395261816a9",
	"tofu@v1.13.1/linux/amd64":   "378ada19d4bc70c43732004e8159be771b23b9a5afdf059e5f8a2b3fa2c70a69",
	"tofu@v1.13.1/linux/arm64":   "9c1ef375aa1852db0b2888aa921b640c71f8140d4682aa4fec99378a64fa7dc3",
	"tofu@v1.13.1/windows/amd64": "5b653d1d95719eeec4ccf55f0e2102081b6f589d788197f1cabeb89cbd4078a7",
	"tofu@v1.13.1/windows/arm64": "b835f4aed6c447dda73f547dec340aa8ef1e7a80a513303091f8169ad7159afc",

	// gitea@v28.1.0 & loom@v28.1.0 — official go-gitea/gitea release sha256 sidecars.
	// Never pin below the release a host's loom database was migrated by: Gitea
	// refuses to open a newer database (v1.27.3 broke Dragon's loom, 2026-10-08).
	"gitea@v28.1.0/darwin/amd64":  "32c2cde3a677a7ca20be1a581851eac707bf1b97476321bef60febaa2167bb90",
	"gitea@v28.1.0/darwin/arm64":  "26eed10447854770894faf7ae6bf5618a8788522c9565e58d5de6a55845226ee",
	"gitea@v28.1.0/linux/amd64":   "ea93cfa4a300564ac457d3903469fea49ec5a4da37d0cebaa435f8e329ea64d0",
	"gitea@v28.1.0/linux/arm64":   "47bf18a8e4602b17910cd660a902541e2c13b67c732f2607da8326fa3cd46805",
	"gitea@v28.1.0/windows/amd64": "68495c963bab1bfcbbe5b48916c7f362a49aca931583575e09763a02ddf63e2d",
	"gitea@v28.1.0/windows/arm64": "04e2bc31d61e8e3335be8816ea7fc6dea22fa723822d9a6159161f95a49bae5a",

	"loom@v28.1.0/darwin/amd64":  "32c2cde3a677a7ca20be1a581851eac707bf1b97476321bef60febaa2167bb90",
	"loom@v28.1.0/darwin/arm64":  "26eed10447854770894faf7ae6bf5618a8788522c9565e58d5de6a55845226ee",
	"loom@v28.1.0/linux/amd64":   "ea93cfa4a300564ac457d3903469fea49ec5a4da37d0cebaa435f8e329ea64d0",
	"loom@v28.1.0/linux/arm64":   "47bf18a8e4602b17910cd660a902541e2c13b67c732f2607da8326fa3cd46805",
	"loom@v28.1.0/windows/amd64": "68495c963bab1bfcbbe5b48916c7f362a49aca931583575e09763a02ddf63e2d",
	"loom@v28.1.0/windows/arm64": "04e2bc31d61e8e3335be8816ea7fc6dea22fa723822d9a6159161f95a49bae5a",

	// qiangli/gitea bashy-build.yml tag bashy-v28.1.0-4. Raw executable
	// digests are from the release SHA256SUMS; loom uses the same Gitea assets.
	"gitea@bashy-v28.1.0-4/darwin/amd64":  "f816bd1cd102ca02550d238f4b8e13b9012bf384cd0fb61910cdedb37d28b947",
	"gitea@bashy-v28.1.0-4/darwin/arm64":  "38b564c311760357a3ee96cebc6094da73899ef3abba9b6fb4e68fe31aa56e9c",
	"gitea@bashy-v28.1.0-4/linux/amd64":   "1b28b1b27a27fac9e04febe79338951e4f5c7bcf48be44b39774e48f8ccbae67",
	"gitea@bashy-v28.1.0-4/linux/arm64":   "4b9ac37fcb78c00c04dc400505fd90f566d5a55ff1c62b9a7865cfd74e31294d",
	"gitea@bashy-v28.1.0-4/windows/amd64": "89281330ad106e1146e86ef5de64424ba51c043c0eec36a6ff0a602d0f5c745c",
	"loom@bashy-v28.1.0-4/darwin/amd64":   "f816bd1cd102ca02550d238f4b8e13b9012bf384cd0fb61910cdedb37d28b947",
	"loom@bashy-v28.1.0-4/darwin/arm64":   "38b564c311760357a3ee96cebc6094da73899ef3abba9b6fb4e68fe31aa56e9c",
	"loom@bashy-v28.1.0-4/linux/amd64":    "1b28b1b27a27fac9e04febe79338951e4f5c7bcf48be44b39774e48f8ccbae67",
	"loom@bashy-v28.1.0-4/linux/arm64":    "4b9ac37fcb78c00c04dc400505fd90f566d5a55ff1c62b9a7865cfd74e31294d",
	"loom@bashy-v28.1.0-4/windows/amd64":  "89281330ad106e1146e86ef5de64424ba51c043c0eec36a6ff0a602d0f5c745c",

	// goreleaser@v2.18.2-bashy.1 — qiangli/goreleaser fork release, built from
	// v2.18.2 + a README fork notice (commit 7af3788) with Go 1.27.2.
	// Provisioned silently by `bashy release`; never a user-facing verb.
	"goreleaser@v2.18.2-bashy.1/darwin/amd64":  "6541f0aed90654fcf69bcdd6979e3a7b9407aabcc450b028d547bb05ba87df4d",
	"goreleaser@v2.18.2-bashy.1/darwin/arm64":  "5e4dce5d497058651b453b14e69a189b8928e01cfb0b6117bab75f4a7badf384",
	"goreleaser@v2.18.2-bashy.1/linux/amd64":   "0801ec64d19e18393e1620d9cccb71ee01af0376b79f961c3e90c6c2f0132b5a",
	"goreleaser@v2.18.2-bashy.1/linux/arm64":   "7b65d7e90db05b980969ab2db42993f35b3946b78d3a800d5d82a7a10232cd3b",
	"goreleaser@v2.18.2-bashy.1/windows/amd64": "6e9ff7dd2d9d88810b26c25d0fafcacca2f0df341209bdf7c6c4c4ab1fbf52cd",
	"goreleaser@v2.18.2-bashy.1/windows/arm64": "c6d83c623d3b5b4ecb4b5bbe2dd18b9a00aded82be536bc9e26d69a733be6eb1",

	// openclaw@2026.10.2 — exact reviewed npm release for feed messaging.
	// The npm tarball is platform-independent (Node runs it), so all six
	// platforms pin the same digest. Provenance, corroborated three ways on
	// 2026-10-14: `npm view` and the registry API independently returned the
	// same tarball URL, shasum 27956be5...85185c9 and integrity
	// sha512-FuLLF+...Trv/EQ==; the downloaded bytes' sha1 and sha512 both
	// match, and the registry publishes SLSA provenance attestations for this
	// version. The sha256 below is of those reviewed bytes. CLI contract
	// (message send --channel/--target/--message, --json receipt with
	// top-level messageId) read from the shipped docs/cli/message.md inside
	// that exact tarball; no upstream service was started. See
	// pkg/binmgr/openclaw.go.
	"openclaw@2026.10.2/linux/amd64":   "d1c979c9ff6c5fb600a4582a7d777e0ef5264f5a570d2e822323a8c508d744fe",
	"openclaw@2026.10.2/linux/arm64":   "d1c979c9ff6c5fb600a4582a7d777e0ef5264f5a570d2e822323a8c508d744fe",
	"openclaw@2026.10.2/darwin/amd64":  "d1c979c9ff6c5fb600a4582a7d777e0ef5264f5a570d2e822323a8c508d744fe",
	"openclaw@2026.10.2/darwin/arm64":  "d1c979c9ff6c5fb600a4582a7d777e0ef5264f5a570d2e822323a8c508d744fe",
	"openclaw@2026.10.2/windows/amd64": "d1c979c9ff6c5fb600a4582a7d777e0ef5264f5a570d2e822323a8c508d744fe",
	"openclaw@2026.10.2/windows/arm64": "d1c979c9ff6c5fb600a4582a7d777e0ef5264f5a570d2e822323a8c508d744fe",

	// yt-dlp@2026.10.21 — reviewed pure Python zipapp (The Unlicense + ISC meriyah + MIT astring, S503.6).
	// Upstream standalone PyInstaller executables bundle mutagen (GPL-2.0-or-later)
	// and are strictly excluded under repository supply-chain policy. The zipapp
	// contains only permissive non-copyleft code (The Unlicense core, ISC meriyah
	// JS parser, MIT astring JS generator) and runs across all six release targets
	// under Python 3.9+ (managed uv CPython 3.15).
	"yt-dlp@2026.10.21/linux/amd64":   "b7af77f686e95f7845ce8d09d21957718febb8b48b30555adb9dd2292ad7bf14",
	"yt-dlp@2026.10.21/linux/arm64":   "b7af77f686e95f7845ce8d09d21957718febb8b48b30555adb9dd2292ad7bf14",
	"yt-dlp@2026.10.21/darwin/amd64":  "b7af77f686e95f7845ce8d09d21957718febb8b48b30555adb9dd2292ad7bf14",
	"yt-dlp@2026.10.21/darwin/arm64":  "b7af77f686e95f7845ce8d09d21957718febb8b48b30555adb9dd2292ad7bf14",
	"yt-dlp@2026.10.21/windows/amd64": "b7af77f686e95f7845ce8d09d21957718febb8b48b30555adb9dd2292ad7bf14",
	"yt-dlp@2026.10.21/windows/arm64": "b7af77f686e95f7845ce8d09d21957718febb8b48b30555adb9dd2292ad7bf14",

	// whisper-cpp-source@v1.9.5 — official upstream stable release source archive (MIT, S503.6).
	// Upstream stable release v1.9.5 publishes no prebuilt standalone CLI binaries
	// (assets_count = 0) and nightly builds (b5454) are excluded by policy.
	// This pinned source tarball provides the admitted source build path across all
	// six native targets when CMake and C/C++ compilation toolchains are present.
	"whisper-cpp-source@v1.9.5/":              "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",
	"whisper-cpp-source@v1.9.5/linux/amd64":   "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",
	"whisper-cpp-source@v1.9.5/linux/arm64":   "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",
	"whisper-cpp-source@v1.9.5/darwin/amd64":  "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",
	"whisper-cpp-source@v1.9.5/darwin/arm64":  "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",
	"whisper-cpp-source@v1.9.5/windows/amd64": "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",
	"whisper-cpp-source@v1.9.5/windows/arm64": "ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720",

	// deno@v2.9.8 — official upstream prebuilt releases (MIT, S503.6).
	// Required by yt-dlp for dynamic YouTube JavaScript signature & challenge solving.
	// Official zip releases contain standalone binary 'deno' ('deno.exe' on windows)
	// with official SHA-256 sidecars verified across all six release targets.
	"deno@v2.9.8/darwin/arm64":  "9f0bf660393da2eaff044cdc7444cb08c73f235849b61d224d825a194ce7c98e",
	"deno@v2.9.8/darwin/amd64":  "4b2f5edd2639b7470f034238b321d7002d8dfb4726d8558f52c17afac370eb2c",
	"deno@v2.9.8/linux/arm64":   "d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905",
	"deno@v2.9.8/linux/amd64":   "e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609",
	"deno@v2.9.8/windows/arm64": "b413b92b735b50c198e8fe3b85af1aa50e29d5f72e229aab701d132286e14cef",
	"deno@v2.9.8/windows/amd64": "cba84b26e0df5ae7f74fc66b86a95b866872a86292ebd84fa1e959927edd93bf",

	// yt-dlp-ejs@0.8.0 — official standalone external JavaScript component for yt-dlp (The Unlicense + ISC + MIT, S503.6).
	// Bundled directly into the pure Python yt-dlp 2026.10.21 zipapp, and pinned here
	// as an independent package and solver script for offline challenge solving and decoupled runtimes.
	"yt-dlp-ejs@0.8.0/":              "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs@0.8.0/linux/amd64":   "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs@0.8.0/linux/arm64":   "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs@0.8.0/darwin/amd64":  "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs@0.8.0/darwin/arm64":  "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs@0.8.0/windows/amd64": "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs@0.8.0/windows/arm64": "79300e5fca7f937a1eeede11f0456862c1b41107ce1d726871e0207424f4bdb4",
	"yt-dlp-ejs-solver@0.8.0/":       "c55987fe697e5b9ee18830163f7af85327e9bb5c3e674b969d38c8d205eaa577",

	// osv-scanner@v2.7.0 — official google/osv-scanner release osv-scanner_SHA256SUMS
	// and independent download sha256.
	"osv-scanner@v2.7.0/darwin/amd64":  "e82c5df7ab0a42dff29a1cd0660711447b56b4c0483ff66ad8634df10fd81a45",
	"osv-scanner@v2.7.0/darwin/arm64":  "d4926ef8da134332543be276dff157e4c170f99ad91fc48e89448a8816bdf70b",
	"osv-scanner@v2.7.0/linux/amd64":   "160c6253e2922e9e0a6a9771c5c4c40a4b3c6090b34a3cdd5e80c96cc2e4218b",
	"osv-scanner@v2.7.0/linux/arm64":   "4061ef4c021ed3c47f203b818f337e351336cc5cd67c0274fc36bd1dfc728dd7",
	"osv-scanner@v2.7.0/windows/amd64": "9964ed64ec9a387391eb4cc006ad5c531154821aef29b793e02c448de4686438",
	"osv-scanner@v2.7.0/windows/arm64": "3e630381c1f1fd3c9c4d447e6ff2ef6c737083371722773db8337eead0f97962",

	"osvscanner@v2.7.0/darwin/amd64":  "e82c5df7ab0a42dff29a1cd0660711447b56b4c0483ff66ad8634df10fd81a45",
	"osvscanner@v2.7.0/darwin/arm64":  "d4926ef8da134332543be276dff157e4c170f99ad91fc48e89448a8816bdf70b",
	"osvscanner@v2.7.0/linux/amd64":   "160c6253e2922e9e0a6a9771c5c4c40a4b3c6090b34a3cdd5e80c96cc2e4218b",
	"osvscanner@v2.7.0/linux/arm64":   "4061ef4c021ed3c47f203b818f337e351336cc5cd67c0274fc36bd1dfc728dd7",
	"osvscanner@v2.7.0/windows/amd64": "9964ed64ec9a387391eb4cc006ad5c531154821aef29b793e02c448de4686438",

	// grype@v0.120.1 — official anchore/grype release grype_0.120.1_checksums.txt
	// and independent download sha256.
	"grype@v0.120.1/darwin/amd64":  "5313004ccbc524c8757521dc3913f1edf4309f56bef06a2fb2d0c0eeade7cc62",
	"grype@v0.120.1/darwin/arm64":  "cf97957fa467d25575ec2cc3228289f391ea51cf88b9cffc5f83dc03d4cbc732",
	"grype@v0.120.1/linux/amd64":   "0a9ee97ef5ae2ee953b0a80098105052e846cdbe319a57d808b519c33cd1343d",
	"grype@v0.120.1/linux/arm64":   "29f47391dc283aa79fcc38e65224cd61f64dec0ecfd0db7074128ebf8ff23514",
	"grype@v0.120.1/windows/amd64": "32e3c811f31822d17592908bafdc6288aaaca3d52583c479167a8dc8399ed65d",

	// gh@v2.102.0 — reviewed cli/cli stable release (2026-09-30). Each archive
	// digest matched two ways: the release's gh_2.102.0_checksums.txt and
	// GitHub's published asset digest (Sprint 457 story 83739c5261a3).
	"gh@v2.102.0/darwin/amd64":  "b245f24eb2bf5f75b426b4c26da3651a107f8d5b6f4fddfbfccc5679041378b3",
	"gh@v2.102.0/darwin/arm64":  "da922c20d1792e5b2cbf375593d7a658acf034c12c84e007e71c76ef959c337e",
	"gh@v2.102.0/linux/amd64":   "bb766f710eef8ede859c18578c72c327597cd4c8a85b06001b1f3843c6019386",
	"gh@v2.102.0/linux/arm64":   "7862c86c72f43df3a2d93ddde6f473285b4e2af61b494849846827e513ef6484",
	"gh@v2.102.0/windows/amd64": "ae64e556ecc240b200f7eba60d550e4bb60d78e860e69dd88c449405b86067f4",
	"gh@v2.102.0/windows/arm64": "5dcf12aa8525eabd0c46ec414f323ab6cf65229fc2cd46543cc705001bbaf223",

	// rclone@v1.75.2 — reviewed rclone/rclone stable release (2026-10-09). Each
	// archive digest matched two ways: the release's SHA256SUMS and GitHub's
	// published asset digest (Sprint 457 story 83739c5261a3).
	"rclone@v1.75.2/darwin/amd64":  "574e1f31cf1c464e5fb0325cb66fcbdeaf1efa1802bd9b17f13c256fd74b6561",
	"rclone@v1.75.2/darwin/arm64":  "610ab7d48615135dfc60b763858b11a426a0d3d1160c1bb76fb0ae6011b02edd",
	"rclone@v1.75.2/linux/amd64":   "349ac8fba6ff65d6247043f1750cdcb518ec5d500ef91463a10d37c0ccdf3702",
	"rclone@v1.75.2/linux/arm64":   "7e1e8d69654941b7b7df84ee74c5f7fb09cce7d5496947fb7bf16b55ff427d10",
	"rclone@v1.75.2/windows/amd64": "8a9db2bad1dc79a65b3348fd857069598e2aab7cf4d118b77b1df23055aff818",
	"rclone@v1.75.2/windows/arm64": "7eb9844c9e5b723b9ef28821891caa17f6d9d1a375c49365cbe04114cec8dcd9",

	// blender@4.2.3 — Blender Foundation 4.2 LTS release (external/blender,
	// Sprint 382 story f5817629a95b). Digest taken from the Foundation's own
	// manifest https://ftp.blender.org/release/Blender4.2/blender-4.2.3.sha256
	// (the same value download.blender.org publishes) and matched against the
	// bytes binmgr downloaded and extracted on noviwin1 (windows/amd64 live
	// smoke, 2026-10-18). No other platform is pinned: linux/amd64 has an
	// official archive but no live verification yet, so it stays fail-closed.
	"blender@4.2.3/windows/amd64": "7f8be9b1dc904e7689b3112659791c29cc9ed9d46ce57c4ea5b31a0621489b3a",

	// gimp@3.2.6 — GIMP 3.2.6 AppImage (GNOME/gimp, GPL-3.0-or-later;
	// external/gimp, Sprint 382 story 95d4747436c8). Digest is the project's
	// own linux/SHA256SUMS row for GIMP-3.2.6-x86_64.AppImage, fetched
	// 2026-10-18 through the download.gimp.org mirror redirector and matched
	// against the 243,476,984 bytes that actually arrived (shasum -a 256 on
	// the authoring host). Windows (installer .exe) and darwin (.dmg)
	// publish no binmgr-consumable artifact and stay fail-closed;
	// linux/arm64 has an official AppImage but no live run yet, so it stays
	// unpinned (digest recorded in external/gimp/EVIDENCE.md).
	"gimp@3.2.6/linux/amd64": "79ea41bc9b06f78fda181849a9ca8e42d83f1124dedb756f4d52352e2465010f",

	// audacity@3.7.3 — Audacity 3.7.3 release (external/audacity,
	// Sprint 382 story 0e5f3dfcbb46). Digests taken from the official
	// CHECKSUMS.txt at https://github.com/audacity/audacity/releases/download/Audacity-3.7.3/CHECKSUMS.txt
	// (fetched 2026-10-18 from the authoring host). Windows zip was also
	// downloaded locally (26,398,933 bytes) and sha256-hashed to the same
	// value; linux AppImage digest is from the same manifest. Darwin
	// publishes only .dmg/.pkg (ErrNoArtifact) so no darwin pin.
	"audacity@3.7.3/windows/amd64": "1d4c91d0bc1b5376f4c8768d48a6e79ab9dcb4600c1162053f61556becb45ce5",
	"audacity@3.7.3/linux/amd64":   "4e7600c3d9f09dca52c7171cc0bfe76abb168436143cd02ecfa3052ab9f7aaa1",

	// karmadactl@v1.19.0 — official karmada-io/karmada release
	// karmadactl-<os>-<arch>.tgz archives. Each digest matched three ways:
	// the release's per-asset .tgz.sha256 sidecar, GitHub's published asset
	// digest, and an independent download + sha256 of the artifact itself
	// (darwin/arm64, 2026-10-20). Upstream ships no Windows asset, so there
	// is no windows pin — Windows stays fail-closed by design.
	"karmadactl@v1.19.0/darwin/amd64": "f4b4ea6b3b33bab72602d62f5122e16be64f5297b79d99efc394dca1233a3755",
	"karmadactl@v1.19.0/darwin/arm64": "f987edc33597f6266edb70ee0626dfce4ff050123c463955c7222cef0b874624",
	"karmadactl@v1.19.0/linux/amd64":  "cf690eacc25ed13b6a27366c1b0b33e0e6edd2833e379922d420a5355550ef3d",
	"karmadactl@v1.19.0/linux/arm64":  "bbda64036fb2e5f2f94eb00a5b58febcb3d6f77a175df81627baed1a65cd954a",

	// kubectl@v1.38.0 — official dl.k8s.io release sidecars (.sha256).
	// darwin/arm64 cross-checked against a separate binary download (S990.2).
	"kubectl@v1.38.0/darwin/amd64":  "6794699814a5bb1f461b8ce06b6c4edde128273810d683032be8a2a752496f68",
	"kubectl@v1.38.0/darwin/arm64":  "6a684d35df8804a63611144380b918cbcc0874a316f0c41917fbb1c167b2b978",
	"kubectl@v1.38.0/linux/amd64":   "1926169e7cc6b4db41157ea544fb523ef2bf610602d2685839e5628fea9c6cdd",
	"kubectl@v1.38.0/linux/arm64":   "221b7e17e75568a6b65f8c73e8c2db5392784c0083328b83e9c80e603817eee0",
	"kubectl@v1.38.0/windows/amd64": "c3e0e4e867cb37aa0e84cb40d7a371701381d9d456798d5fa723dc3b440fbd63",
	"kubectl@v1.38.0/windows/arm64": "506ecf235394f623acaa617ca7fdde68c1b51ae6030fcbd61b149ec1ea57524f",

	// helm@v4.3.3 — official get.helm.sh release sidecars (.sha256sum).
	// darwin/arm64 cross-checked against a separate tarball download (S990.2).
	"helm@v4.3.3/darwin/amd64":  "5507653dc84c6df03802241446486777b421737ea15cf16f5bc59db8b31244fe",
	"helm@v4.3.3/darwin/arm64":  "f9159afca8952e25e7fd4f9b74b07cb402b11a6c38c5366f930cfd2ef27f5462",
	"helm@v4.3.3/linux/amd64":   "6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656",
	"helm@v4.3.3/linux/arm64":   "4df87b2eb63600185b960efb3eb16524e4cc50a0165555943639fae4ca462637",
	"helm@v4.3.3/windows/amd64": "b2cba65f8ec3de4f35ce499a1ea09774568cf8bca1b61569ef52bc67c5b8f011",
	"helm@v4.3.3/windows/arm64": "3b01de277bf3bfe2452f28ba6b95609cb5cd7f1cec4e551f33e24ff7b564c5f9",

	// act@v0.2.99 — official nektos/act checksums.txt (S990.2).
	"act@v0.2.99/darwin/amd64":  "67129cc527906cad2cbfe90fbae73d0fc9c077d481c8fea2da874c94e0500203",
	"act@v0.2.99/darwin/arm64":  "53e650238211e6af86458c252e896dac30497eb16fecf08dd7fef4d9ce6eec5b",
	"act@v0.2.99/linux/amd64":   "244abf6b011257ae959be907d618a8243863991020190c9107e151b545e32cdd",
	"act@v0.2.99/linux/arm64":   "e7544abd0d74a06fd63a158a45c0f935c54a3f8759bf4c615034b1eb66d3a950",
	"act@v0.2.99/windows/amd64": "f65de87205f8a45bf73d8fc63819cab65f60195f1e815a4c472e944af723d6a6",
	"act@v0.2.99/windows/arm64": "61da54b51aa3bbb4597665d3b42b814ee3b7dce2b3c5462e261a8f62592d709c",

	// mise@v2026.12.19 — official jdx/mise SHASUMS256.txt (S990.2).
	"mise@v2026.12.19/darwin/amd64":  "177958f2fdb405c0172e7d89eea77be0645f3bf88ee7652815fe4d7e98127f39",
	"mise@v2026.12.19/darwin/arm64":  "ada2d1804276f4c4b7cd0cd289b54929f385ae2a2a55ac413ca79037da155bcd",
	"mise@v2026.12.19/linux/amd64":   "7fee46c8757c9f54917b913f79658f9861b0f9fe02034c415277c94a6958fcf9",
	"mise@v2026.12.19/linux/arm64":   "7f2ecbb43caa10644b2ecc0f8e8b31a51005632582f93a74d1cbcce374e4c954",
	"mise@v2026.12.19/windows/amd64": "c381eb0de2044dac9c2eb7e42702ff00987e7d14dc8e65d282098d7e51f61309",
	"mise@v2026.12.19/windows/arm64": "0d1ed9c424d445db8fd963148013c3ba1278afc54150e5c8a8a83e7faacafb0e",

	// bun@bun-v1.4.2 — official oven-sh/bun SHASUMS256.txt (S990.2).
	"bun@bun-v1.4.2/darwin/amd64":  "80520d7e17526308c9185d261679ac6d27798d3803a0e9f7ff9121ab8affb012",
	"bun@bun-v1.4.2/darwin/arm64":  "90987a3a16d7db556d886ac3d551e7b6d3edf0a1cf43acaed622e8676be1d12f",
	"bun@bun-v1.4.2/linux/amd64":   "36368faef7527875d5ffa52e53cd48021741f2a83eb6208a8dd64068d422a913",
	"bun@bun-v1.4.2/linux/arm64":   "54328bbc2d9c8e0c9f892c544d66c57a83b84139e34909e5ee81758f1ac8fda7",
	"bun@bun-v1.4.2/windows/amd64": "ce4c17497b2f29712a99d3d53f028de28cd42e3bacb8589599e7f000e49b6405",
	"bun@bun-v1.4.2/windows/arm64": "a7a16b876a305fd1029c66dbd27007b4f6112ae896532f675878731a21e50cfd",

	// cmake@4.3.3 — official Kitware/CMake cmake-4.3.3-SHA-256.txt (S990.2).
	// darwin/amd64 and darwin/arm64 share macos-universal.tar.gz.
	"cmake@4.3.3/darwin/amd64":  "5221a13450c7a0219a2a0d1b6c9085eb06489721fafd8488ccebc1584175d2fb",
	"cmake@4.3.3/darwin/arm64":  "5221a13450c7a0219a2a0d1b6c9085eb06489721fafd8488ccebc1584175d2fb",
	"cmake@4.3.3/linux/amd64":   "927b2368a946c37269c3a66225ab00544e756459cdd0b5d0da438694fb9ff802",
	"cmake@4.3.3/linux/arm64":   "9ea38356dbd3e32e51029a3e09a0f2f8e117ef4fbcaad7a21ffb36409bbd5cb4",
	"cmake@4.3.3/windows/amd64": "935ade9e5e8723583c07f44c5592cea2a1c8f65c56ca7e07b34c025c880e0bd6",
	"cmake@4.3.3/windows/arm64": "db6e902b5ba6a08d0abed136763c4bd95adda17e882d659c0f5d14fe158f7395",

	// uv@0.13.0 — official astral-sh/uv per-asset .sha256 sidecars (S990.2).
	"uv@0.13.0/darwin/amd64":       "5f44dcbde809b632f47c36fadb241cb4d6f9af71d0c8f172b5d2026d3dde742c",
	"uv@0.13.0/darwin/arm64":       "a9c1b29002cf3c83f07fa9cd8a887a3be0107d90e23189721221e7257db8e3d6",
	"uv@0.13.0/linux/amd64":        "1468ebd5a5541121837c5a2817b9972ba6090fa6caa3d142620850a47fb75154",
	"uv@0.13.0/linux/arm64":        "3ccfb6af6e242433eb552f7d9676abd5412c6595c497e990d9c8cb7b5bd4d2c3",
	"uv@0.13.0/windows/amd64":      "088962f9e7b7bd9ea740c04c650b2a21c8928c345bd99ac24350dc924dba656c",
	"uv@0.13.0/windows/arm64":      "cb54028b59aa87f11cf6dec293ce000420043a49a8aea522e822a671321f8932",
	"uv-musl@0.13.0/linux/amd64":   "b0828fc4cdc47d65951e94b5f0a15a5364420e8dcd88723f3b21e7a2eb30bbc3",
	"uv-musl@0.13.0/linux/arm64":   "281ca6cf43f4e26e35474839ad4861be86de42af2682f74134460f5b2071b96d",

	// No ollama pins, by design: per docs/bashy-service-supply-chain-policy.md
	// (Sprint 436, story 8d1e72e5dff6) bashy never downloads or execs a
	// third-party ollama release archive — the bashy-signed embedded runner
	// (story 732cbb22) is the only supported runtime — so there is nothing to pin.
}

// PinnedSHA256 returns the committed sha256 for a tool tuple, if one exists.
func PinnedSHA256(name, version, platform string) (string, bool) {
	return pinnedSHA256(name, version, platform)
}

// pinnedSHA256 returns the committed sha256 for a tool tuple, if one exists.
func pinnedSHA256(name, version, platform string) (string, bool) {
	sha, ok := pinnedDigests[name+"@"+version+"/"+platform]
	if !ok {
		if strings.HasPrefix(version, "v") {
			sha, ok = pinnedDigests[name+"@"+strings.TrimPrefix(version, "v")+"/"+platform]
		} else {
			sha, ok = pinnedDigests[name+"@v"+version+"/"+platform]
		}
	}
	if !ok {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(sha)), true
}

// weakChecksumAllowed reports whether the operator has explicitly accepted an
// md5-only integrity check for a download that has no sha256/sha512 and no pin.
// Off by default: the secure posture is to refuse.
func weakChecksumAllowed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BASHY_ALLOW_WEAK_CHECKSUM"))) {
	case "", "0", "false", "off", "no":
		return false
	default:
		return true
	}
}
