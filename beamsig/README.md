# beamsig

Every commit an agent makes in a [Teleport Beam](https://goteleport.com/docs/beams/),
signed by that Beam.

Agents run in ephemeral sandboxes and commit as the person who launched them.
Standard tooling cannot tell you which sandbox produced a commit. beamsig signs
work inside a Beam with the Beam's own Teleport certificate. Later, anyone
holding only the cluster's public CA can check *"this was signed by beam
`<uuid>` of cluster `<host>`, owned by `<user>`, during `<time window>`"*, long
after the Beam and its certificates are gone.

![A signed commit, git log naming the Beam, and a verification that correctly fails](demo/beamsig-commit.gif)

It covers git commits first and arbitrary files second. It includes a
[browser extension](extension/) that shows beam signatures on GitHub, which
reports them as "Unverified".

> [!NOTE]
> This is a hackathon proof of concept, not a product. Read
> [Limitations](#limitations) before relying on it.

## The problem

Here is one beam-signed commit, read three ways:

| | What it says |
|---|---|
| `git log --show-signature` | `Good "git" signature for root` |
| GitHub | **Unverified**, `reason: unknown_signature_type` |
| The certificate inside the signature | `beam-3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a`, cluster `example.beams.run`, owner `owner@example.com` |

Git can tell you the signature is valid, but `root` is just a login principal
shared by every certificate in the cluster. GitHub has no notion of an SSH
certificate authority. The identity of the Beam is in the certificate's
extensions, which neither tool reads.

## Quick start

From your machine, after logging in to your Beams cluster with `tsh`:

```bash
cd beamsig
./main.sh                        # create a new Beam, then set up beamsig on it
./main.sh my-beam             # or set up an existing Beam (name or UUID)
```

![main.sh installing beamsig onto a Beam](demo/beamsig-install-short.gif)

`main.sh` packs this directory, copies it to the Beam with `tsh beams scp`, and
runs `setup-beamsig.sh` there over `tsh beams exec`. The Beam needs no git
credentials and clones nothing. It only reaches its own cluster, for the public
CA export. Setup builds a virtualenv, pins the cluster's CA, writes
`~/.gitconfig`, then signs and verifies a throwaway commit to prove the chain
works.

Then, on the Beam:

```console
$ git commit -m "a beam did this"
$ git log --show-signature
commit f75f43d42e5f3676cf8fee105133d5688851a620
Good "git" signature for beam-6f1c8a52-3d4e-4b7a-9c21-0e5d7b8a9f34@example.beams.run with ECDSA-CERT key SHA256:nEX9b2JV…
  cluster (example.beams.run)
  └── user (owner@example.com)  (the beam acts for them; NOT the signer)
      └── beam (brisk-otter)
  bot instance  0b7e2f4c-9a13-4d58-8e6b-3c2f1a9d7e05
  roles         beam, editor, access, auditor, beam-user, bot-beam-6f1c8a52-3d4e-4b7a-9c21-0e5d7b8a9f34
  cert window   2026-11-30T16:52:44Z .. 2026-12-01T04:53:39Z
  commit time   2026-11-30T17:09:39Z  in window
  teleport CA   SHA256:7xwAmo1r0BBrYM0GODSDUt0vkTjJU+ksYagni1tC5qk

$ git log -1 --format='%G? %GS'
G beam-6f1c8a52-3d4e-4b7a-9c21-0e5d7b8a9f34@example.beams.run
```

The lines under `Good` are the delegation chain, as `tsh status` shows it:
the cluster that issued the certificate, the person the Beam acts for, and
the Beam itself, which is the signer. `%GS` names the cluster whose CA
verified the signature, because a beam UUID is unique only inside its tenant,
or `?` when that CA carries no cluster label.

Every repository on the Beam now signs as the Beam. Remove it with
`./main.sh my-beam --uninstall`. Other options: `--no-autosign` (don't sign by
default; commit with `-S`) and `--showsig` (make plain `git log` verify and
show every commit's signature, which is slow on a long history and changes
output that scripts read). Tags are not signed by default; use `git tag -s`.

### Installing in place

On a Beam that already has this checkout:

```bash
sudo apt-get install -y python3-venv      # if needed
./bin/setup.sh                            # venv, gRPC stubs, Teleport CA export
./bin/install-global.sh                   # beam-wide git signing
```

`./bin/install-global.sh --uninstall` undoes it, putting back whatever each
`~/.gitconfig` setting held before. A setting you have changed since is left
as you set it.

### Verifying anywhere else

Signing needs a Beam. Verifying does not: run `./bin/setup.sh` on any machine
with Python 3, and use `bin/beamsig verify-commit` as below.

## Using it

```bash
# a commit (defaults to HEAD)
./bin/beamsig verify-commit <rev> -C <repo> --beam-id <uuid> --cluster <cluster>

# a file
./bin/beamsig sign build.tar.gz -o build.tar.gz.sig
./bin/beamsig verify build.tar.gz -s build.tar.gz.sig --claimed-time "$(date -u +%s)"

# an attestation bundle over several files
./bin/beamsig attest out1.bin out2.bin -o bundle.json
./bin/beamsig verify-attestation bundle.json --subject-dir .

# trust, and inspection
./bin/beamsig trust other-tenant.beams.run      # pin a cluster's CA ahead of time
./bin/beamsig trust --list
./bin/beamsig inspect -s fixtures/sig-from-cert.sig
./bin/beamsig avatar <cluster>/<beam-id>   # or a commit, verified as verify-commit does
```

Try it on the committed fixtures, with no Beam:

```bash
./bin/beamsig verify fixtures/msg.txt -s fixtures/sig-from-cert.sig -n git \
    --ca fixtures/teleport-user-ca.txt --claimed-time 1791212000 --json
```

```json
{
  "ok": true,
  "beam_id": "3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a",
  "bot_name": "beam-3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a",
  "bot_instance_id": "7d2a9c41-0e8b-4f63-b5d7-2a1c6e9f3b80",
  "delegation_session_id": "5e8b3f2d-9c47-4a1e-8d06-b3f7a2c9e514",
  "cluster": "example.beams.run",
  "cluster_claimed": "example.beams.run",
  "cluster_pinned": true,
  "cluster_trust": "pinned",
  "owner": "owner@example.com",
  "delegation_chain": [
    {"kind": "cluster", "name": "example.beams.run"},
    {"kind": "user", "name": "owner@example.com"},
    {"kind": "beam", "name": "", "beam_id": "3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a"}
  ],
  "delegation_source": "key id",
  "roles": ["editor", "access", "auditor", "beam-user"],
  "principals": ["root", "beams", "-teleport-internal-join"],
  "signing_key_fp": "SHA256:9n9fPnjmPFQFPxzlp/bHtK3SFmNB1NkGAaxUdz0w/GQ",
  "ca_fp": "SHA256:7xwAmo1r0BBrYM0GODSDUt0vkTjJU+ksYagni1tC5qk",
  "valid_after": 1791210987,
  "valid_before": 1791214647,
  "claimed_time": 1791212000,
  "claimed_time_source": "--claimed-time",
  "warnings": []
}
```

(Abridged; `--json` also reports the namespace, payload digest, login IP,
serial and signature algorithm. This fixture is in the earlier Beams format,
so the chain comes from the Key ID and the beam has no alias. On current Beams
`delegation_source` is `delegation@goteleport.com` and the beam link carries
the alias.)

**The exit code is the contract:** `0` verified, `2` invalid, `3` untrusted
tenant. `ok` is never `true` on a failure path. Never grep the output for
`Good`. Both `git verify-commit` and `ssh-keygen -Y verify` print it on a line
*before* failing.

For a commit, the claimed time is the committer date. For a file, pass
`--claimed-time`. Without it, nothing checks *when* the signature was made, and
the result carries a warning saying so.

## How it works

Three facts make a beam signature self-contained.

**The Beam signs with its certificate.** A Beam's credentials hold no private
key. Current Beams keep them in a tsh profile (`~/.tsh/keys/<cluster>/`), and
earlier ones in a tbot identity file (`$TELEPORT_IDENTITY_FILE`). beamsig reads
either. Their `BEGIN PIV YUBIKEY PRIVATE KEY` block is a reference to PIV slot
`0x9A` on a virtual hardware key, and the key itself is non-exportable, behind
Teleport's hardware key agent (gRPC over TLS on `agent.sock` in
`$TELEPORT_LOGIN_AGENT_DIR`, formerly `$TELEPORT_KEY_AGENT_DIR`, with no client
authentication). So `ssh-keygen -Y sign -f <key>` cannot work, and
beamsig asks that agent for every signature. Because it signs with the
*certificate* rather than the bare key, the SSHSIG blob embeds the entire
OpenSSH certificate.

**The certificate names the Beam.** The identity is in certificate extensions:
`bot-name@goteleport.com = beam-<uuid>` and the bot instance. On current Beams
there is also `beam-id@goteleport.com`, and `delegation@goteleport.com`, a
signed chain from the owner to the Beam that includes the Beam's alias (on
earlier ones, `delegation-session-id@goteleport.com`). When the certificate
names the Beam more than once, beamsig requires every mention to agree. `ssh-keygen -Y verify` never reads
them. It matches only principals (`root`, `beams`), which every user
certificate in the cluster shares, so it reports `Good "git" signature for root`
even for a certificate carrying a forged `bot-name`. beamsig requires the
certificate to chain to a pinned Teleport user CA and `bot-name` to be
`beam-<uuid>`. It then checks the claimed time against the certificate window.

**Anyone can verify it offline.** You need the signature, the signed bytes and
the cluster's ~200-byte user CA (`GET https://<cluster>/webapi/auth/export?type=user`).
You don't need the cluster, the network or the Beam. A signature still
verifies against its long-expired certificate.

For git, `bin/install-global.sh` sets `gpg.ssh.program` to
`bin/git-beamsig-keygen`, a drop-in for `ssh-keygen`. On verify, the real
`ssh-keygen` still does the chain and time-window check, and the beam checks
run on top. If either fails, `%G?` is `B` or `U` and the exit code is non-zero.
On sign, it reads the *current* certificate each time and talks to the agent
directly. The certificate is reissued during the Beam's life, so a
`user.signingkey` file would otherwise go stale ("agent refused operation"),
and no ssh-agent or `SSH_AUTH_SOCK` is needed.

## Reading a beam signature

A verified result is a narrow claim. Any UI over these results, including this
project's own output and the extension, should follow these rules.

**The signer is a sandbox, never a person.** The owner is the human the Beam
acts for: the first user in the delegation chain on current Beams, and the
certificate's Key ID on earlier ones (current Beams use `bot-beam-<uuid>` as
the Key ID). Do not render the owner as "signed by". Say *signed by beam
`brisk-otter` on behalf of `owner@example.com` (did not review this)*.
Anything running inside the Beam can sign as the Beam: the signing agent has
no PIN, no touch and no client authentication.

**The alias is attested only when the certificate carries it.** On current
Beams it is in the signed delegation chain, so `beam_alias` is attested. On
earlier Beams it appears in no certificate, extension or OID: the UUID-to-alias
mapping is live cluster state deleted with the Beam. Either way aliases may be
reused by later Beams, so the UUID remains the identifier to match on.

**The timestamp is a window the signer chose.** See
[Limitations](#limitations). Show the certificate window as a range, not
"signed at 15:53:53".

**A signature is provenance, not trust.** The delegation chain, cluster →
owner → beam, says where the work came from, and nothing about whether it is
good. Anyone can run a Teleport cluster whose beams verify as *that* cluster,
and a beam of another tenant verifies just as well as one of yours. So lead
with the cluster, not a checkmark, which reads as "trusted": beamsig's output
leads with the chain, and the extension's panel and badges lead with the
cluster and draw no tick. Treat a Beam's identity as the pair *(cluster,
beam id)*.

So results come in three tiers: **attested** (from the certificate, chained to
a CA), **self-reported** (exact time, and the alias on earlier Beams) and **not
checked** (everything in `warnings`).

## Trust: per tenant

Nothing is wired to one cluster. Pins are cluster-labelled files:

```
~/.config/beamsig/trusted/<cluster>.ca      operator pins (beamsig trust, install-global.sh --trust)
~/.config/beamsig/discovered/<cluster>.ca   CAs fetched on first use
```

**The authoritative cluster comes from the pin, never from the certificate.**
`teleport-route-to-cluster` is only a claim by whoever signed the certificate,
so once two tenants are trusted, either could mint a certificate claiming to be
the other. beamsig reports the cluster the *verifying CA* is pinned for, and
flags a disagreeing claim:

```
teleport cluster     : other-tenant.beams.run
cluster claimed      : example.beams.run   (NOT authoritative)
! certificate claims cluster 'example.beams.run' but was signed by the CA pinned
  for 'other-tenant.beams.run'; treating 'other-tenant.beams.run' as authoritative
```

The JSON carries the same distinction: `cluster` is authoritative,
`cluster_claimed` is display-only, and `cluster_trust` is `pinned`,
`discovered` or `unlabelled`. An unlabelled pin cannot vouch for a cluster
name, so beamsig falls back to the claim and warns.

**CA discovery is automatic for Beams tenants.** When a certificate names a
cluster matching `*.beams.run` or `*.beams.sh` that you have no CA for,
beamsig fetches `https://<cluster>/webapi/auth/export?type=user` over verified
HTTPS, so WebPKI authenticates the hostname. It caches the result under
`discovered/` and reports it as discovered. A pin always wins: when a CA is already pinned or
cached for the cluster a certificate claims and did not sign it, nothing is
fetched. A CA cached for one cluster never vouches for a certificate that
claims another, so the signature fails as a false cluster claim (exit `2`).
Only a CA you pinned yourself can verify a certificate that claims another
cluster (as in a root/leaf setup), and it reports its own cluster, as above.
Discovery also regenerates `allowed_signers`, so `git log` (which goes through
stock `ssh-keygen`) agrees with `beamsig verify-commit`.

| Option | Effect |
|---|---|
| `--cluster <name>` | require this exact cluster; fail otherwise |
| `--discover-allow '<glob>'` | replace the `*.beams.run`, `*.beams.sh` allowlist (repeatable; `'*'` for any) |
| `--offline` / `BEAMSIG_OFFLINE=1` | never fetch; local pins and cache only |
| `--ca <file\|dir\|https-url\|cluster=file>` | verify against these anchors instead of the store (a cluster pinned in the store is still never discovered) |
| `beamsig trust <cluster>` | pin a CA deliberately, ahead of time |

`--ca` seeds the anchors. It does not restrict them: a `--ca` labelled with a
cluster (a Teleport export carries `clustername=`) pins that cluster, but an
unlabelled one does not, so with discovery on the right CA can still be
fetched. Use `--offline` to make your anchors the only authority.

A commit from a tenant with no CA (outside the allowlist, or offline) shows as
`%G?` = `U`, *good signature, unknown trust*, not `B`. `git log --show-signature` explains:

```
Good "git" signature with ECDSA-CERT key SHA256:qoOp6kLYO6Fq3b3H2pihOAxceLdem6G04adObAuSdmk
UNTRUSTED TENANT: the signature is intact, but we have no CA for the cluster it names.
  claims cluster  other.example.com  (from the certificate; not checked)
  claims beam     5d41402a-bc4b-2a76-b971-9d911017c592  (not checked)
  issuing CA      SHA256:48TyCfGeffUJFJ8EF60O5RtCnnoFQ8oanLMqS3xy/rU
  cluster 'other.example.com' is outside the discovery allowlist ['*.beams.run', '*.beams.sh']; pin it explicitly with `beamsig trust other.example.com` if you mean to accept it
```

`beamsig verify*` exits `3` for this case.

## Robot avatars

Each Beam has a deterministic robot, generated from its cluster and UUID, which
appears beside `git log` output, in `beamsig avatar`, and in the browser
extension. The CLI renders the same robot as the extension, from
`extension/tools/avatar/teleport_avatar.py`, so the two cannot drift. It needs
`cairosvg`, which is optional in `requirements.txt` and needs `libcairo2`.
Without it, the robot is silently skipped.

`git log` always gets Unicode half-blocks, because inline images (iTerm2,
kitty) do not survive a pager. `BEAMSIG_AVATAR=off|blocks|iterm|kitty|auto` is a
preference. `BEAMSIG_AVATAR_FORCE=1` sends an image anyway, which only helps
if your pager passes escapes through.

**It is a recognition aid, never evidence.** It is a pure function of the
cluster and UUID, so anyone can draw any Beam's robot.

## Limitations

- **Backdating.** The Beam key never rotates. Only the certificate is
  reissued, and every certificate the Beam has held binds the same key. So a
  signer can embed an older certificate and choose the validity window a
  verifier sees. `beamsig sign --cert-from <archived identity>` backdated a
  signature 34 minutes with full verification success (see
  `fixtures/backdated.sig`). The real time bound is *"somewhere in this Beam's
  lifetime"*, not the certificate window (61 minutes on earlier Beams, about
  12 hours on current ones). Fixing it needs an RFC 3161 timestamp or a
  server-side audit anchor.
- **The commit date is the signer's claim.** For commits, the time checked
  against the window is the committer date, which the signer writes.
- **Every signature carries the owner's email address**, permanently.
- **Anything in the Beam can sign as the Beam.**
- **No revocation.** A signature from a compromised Beam keeps verifying.
- **GitHub will say "Unverified"** for every beam-signed commit. Use the
  [extension](extension/) to see what the certificate says.
- `install-global.sh` signs in *every* repository on the Beam, including ones
  pushed to GitHub.

[`REPORT.md`](REPORT.md) is the full write-up: what was measured, what a
verified signature does and does not prove, the experiments behind each claim,
and feature requests and papercuts for Beams and Teleport.

## Development

```bash
python3 -m venv venv
venv/bin/pip install -r requirements.txt -r requirements-dev.txt
venv/bin/python -m pytest                     # offline, no Beam needed

cd extension && npm install && npm test       # extension unit + jsdom tests
```

The fixtures in `fixtures/` are synthetic: `fixtures/make-fixtures.py` mints
them offline in the same shape as real beam signatures, for a beam of
`example.beams.run`, under a CA derived from a public seed. **Never pin the
fixture CA outside a test.** Regenerate them with
`python3 fixtures/make-fixtures.py`. The test suite fails if the committed
copies drift.

The scripts behind `REPORT.md` are in [`experiments/`](experiments/), and most
need a live Beam. The demo GIFs are rebuilt with `demo/make-gifs.sh` (see
[`demo/README.md`](demo/README.md)).

## Layout

| Path | What |
|---|---|
| `main.sh` | install onto a Beam from your machine, over `tsh beams scp` / `exec` |
| `setup-beamsig.sh` | runs on the Beam: unpack, build, configure, smoke-test, `--uninstall` |
| `bin/beamsig` | CLI: `sign`, `verify`, `verify-commit`, `attest`, `verify-attestation`, `trust`, `inspect`, `avatar` |
| `bin/git-beamsig-keygen` | drop-in `gpg.ssh.program`: beam-aware `git log` / `git verify-commit`, and rotation-proof signing |
| `bin/install-global.sh` | beam-wide `~/.gitconfig` setup (`--trust <cluster>`, `--uninstall`) |
| `bin/setup.sh` | virtualenv, gRPC stubs, CA export |
| `bin/beamsig-agent`, `bin/start-agent.sh` | an ssh-agent over the hardware key agent, for stock `ssh-keygen` |
| `bin/split-identity.sh` | split a tbot identity file (earlier Beams) into its parts |
| `bin/make-allowed-signers.sh` | turn the Teleport CA export into valid `allowed_signers` |
| `beamsig/` | the Python library: wire format, certificate and SSHSIG parsing, the verifier, discovery, attestation |
| `extension/` | browser extension that shows beam signatures on GitHub |
| `fixtures/` | synthetic signatures, CA exports and an attestation bundle, plus the generator |
| `tests/` | Python test suite |
| `experiments/` | the experiment scripts, logs and CMS fixtures behind `REPORT.md` |
| `demo/` | asciinema casts, GIFs and the script that generates them |
| `proto/` | Teleport hardware key agent and Beams protobufs, vendored from `gravitational/teleport` |
| `REPORT.md` | the findings write-up |

`main.sh` packs from `git ls-files --cached --others --exclude-standard`, so
local edits travel but anything `.gitignore`d stays behind. That includes the
throwaway private keys the experiments mint under `exp5/` and
`exp-multitenant/`, and archived copies of the identity file. Nothing outlives
the Beam.

## License

[Apache 2.0](LICENSE).
