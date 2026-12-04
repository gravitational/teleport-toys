# beamsig

Sign every commit an agent makes in a beam with that beam's Teleport certificate, and check the signature on any machine, long after the beam is gone.

An agent in a beam pushes to GitHub as the person who started the beam, so GitHub can't tell you which beam wrote a commit. With beamsig, anyone holding the cluster's public CA can confirm which beam signed it. beamsig also signs files, and its browser extension shows beam signatures on GitHub.

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/). Install the client tools and sign in. Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

You also need:

- macOS or Linux. The beamsig scripts are bash.
- git, and Python 3.10 or later with the `venv` module, to verify signatures on your computer.
- Chrome, Edge, Brave, or Firefox 129 or later, for the GitHub extension.

## How it works

A beam's Teleport certificate names the beam, and its private key never leaves Teleport's key agent in the beam. beamsig asks that agent to sign with the certificate, so every signature carries the whole certificate. A verifier needs only the signature, the signed bytes and the cluster's public user CA from `https://example.beams.run/webapi/auth/export?type=user`, and a signature still verifies after its certificate expires.

`./main.sh` packs your checkout, copies it to the beam with `tsh beams scp`, and runs setup there with `tsh beams exec`. Setup installs `python3-venv` from apt if needed and Python packages from PyPI, pins your cluster's CA, sets `~/.gitconfig` so every repository in the beam signs as the beam, and signs and verifies a test commit. The beam needs no git credentials.

## What a signature proves

A verified signature says that a beam with this UUID, in this cluster, acting for this owner, signed these bytes with a certificate valid during this window. It records where the work came from and says nothing about its quality. A beam of another cluster verifies as well as one of yours. Identify a beam by its cluster and UUID together, because aliases can be reused. Read [Limitations](#limitations) before you rely on the owner or the time.

## 1. Install beamsig on a beam

Clone the repository and start a beam. `tsh beams ls` shows the beam's name in the **ID** column. Install beamsig on it from the `beamsig` folder:

**Local terminal**

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys/beamsig
tsh beams add
tsh beams ls
./main.sh <beam-name>
```

`./main.sh` with no beam name creates a beam first, which needs `jq`. Setup ends like this:

```text
Verifying end to end...
Signed and verified as beam-<uuid>

Read "Limitations" in /home/beams/.beamsig/README.md before relying on a signature.

beamsig is ready. Connect with: tsh beams ssh <beam-name>
Then: git commit, and git log will show the Beam that signed.
Remove it with: ./main.sh <beam-name> --uninstall
```

Two install options go after the beam name:

- `--no-autosign` doesn't sign by default. Sign a commit with `git commit -S`.
- `--showsig` makes plain `git log` verify and show every signature. It's slow on a long history and changes output that scripts read.

Tags aren't signed by default. Use `git tag -s`.

To remove beamsig, run the command below. It puts back your earlier `~/.gitconfig` settings, except any you've changed since.

**Local terminal**

```sh
./main.sh <beam-name> --uninstall
```

## 2. Commit from the beam

**Local terminal**

```sh
tsh beams ssh <beam-name>
```

beamsig sets the git author to `beam-<uuid>` with the owner's email address. Commit in any repository:

**Inside the beam**

```sh
git commit -m 'A beam did this'
git log --show-signature -1
```

Below the `Good "git" signature for beam-<uuid>@example.beams.run` line, git prints the delegation chain from cluster to owner to beam. The beam is the signer. Plain `git log` shows no signatures unless you installed with `--showsig`.

## 3. Verify a commit on another machine

Verifying needs no beam. Set up the verifier once in your clone, then verify a commit in any repository that has it, such as a clone of `my-org/my-repo`:

**Local terminal**

```sh
./bin/setup.sh
./bin/beamsig verify-commit <commit> -C path/to/my-repo
```

`--beam-id <uuid>` and `--cluster example.beams.run` require a specific beam or cluster. `--json` prints JSON.

The first time you verify a commit from a `*.beams.run` cluster, beamsig fetches that cluster's CA over HTTPS, caches it, and reports it as discovered. `--offline` stops any fetch. For other clusters, see step 6.

The exit code is the result: `0` verified, `2` not verified, `3` untrusted cluster (no CA for it, printed as `UNTRUSTED TENANT`). Scripts should check the exit code, never the text.

## 4. See beam signatures on GitHub

GitHub labels every beam-signed commit **Unverified**, because it can't check SSH certificates. The beamsig extension verifies the signature in your browser and adds its own panel next to GitHub's badge. There's nothing to build:

- **Chrome, Edge or Brave.** Open `chrome://extensions`, turn on **Developer mode**, click **Load unpacked**, and choose the `extension` folder.
- **Firefox 129 or later.** Open `about:debugging#/runtime/this-firefox`, click **Load Temporary Add-on**, and choose `extension/manifest.json`. Firefox removes it when it restarts.

Open a beam-signed commit on github.com. Below the **Unverified** badge, a panel appears, headed with the beam's cluster and **Signed by beam**. Commit lists get a `<cluster> › beam` badge on up to 10 rows per page view by default.

The extension fetches the CA of any `*.beams.run` or `*.beams.sh` cluster and pins the first CA it gets for each. Its options page takes a read-only GitHub token, needed for private repositories and to go past GitHub's limit of 60 requests an hour. You can also change the discovery list there, or paste another cluster's CA.

## 5. Sign files and attestations

Sign a file, or write one signed attestation bundle for several files:

**Inside the beam**

```sh
~/.beamsig/bin/beamsig sign build.tar.gz -o build.tar.gz.sig
~/.beamsig/bin/beamsig attest out1.bin out2.bin -o bundle.json
```

Verify them on any machine where you ran `./bin/setup.sh`:

**Local terminal**

```sh
./bin/beamsig verify build.tar.gz -s build.tar.gz.sig --claimed-time <unix-time>
./bin/beamsig verify-attestation bundle.json --subject-dir .
```

Pass the claimed signing time as `--claimed-time`. Without it, nothing checks when the file was signed, and the result warns you. `--subject-dir` checks each file's SHA-256 against the bundle, which names files by base name only.

## 6. Trust another cluster

beamsig fetches CAs by itself only for `*.beams.run` and `*.beams.sh` clusters. To verify a beam of any other Teleport cluster, or to verify offline, pin the cluster's CA first:

**Local terminal**

```sh
./bin/beamsig trust teleport.example.com
./bin/beamsig trust --list
```

Confirm the printed fingerprint with the cluster's operator, because fetching it over HTTPS only proves you reached the host. Pins live in `~/.config/beamsig/trusted/<cluster>.ca`, and beamsig won't replace a pin with a different CA. Inside a beam, run `~/.beamsig/bin/beamsig trust <cluster>` so its `git log` trusts the cluster too.

A result names the cluster of the CA that verified it. The cluster in the certificate is only a claim, and beamsig warns when the two disagree.

## Verify

Check the latest commit in the beam:

**Inside the beam**

```sh
git log -1 --format='%G?|%GS'
~/.beamsig/bin/beamsig verify-commit HEAD
echo $?
```

Expect `G|beam-<uuid>@example.beams.run`, then `VERIFIED`, the owner marked `NOT the signer`, `claimed time in window: yes`, and exit code `0`.

On your computer, check the verifier against the test signatures in the clone, with no beam and no network:

**Local terminal**

```sh
./bin/beamsig verify fixtures/msg.txt -s fixtures/sig-from-cert.sig -n git \
    --ca fixtures/teleport-user-ca.txt --claimed-time 1791212000
```

It prints `VERIFIED` and exits `0`.

## Troubleshooting

- **`Install tsh and log in`** or **`Install jq`.** Install the missing tool. `jq` is needed only when `./main.sh` creates the beam.
- **`This is not a git clone`.** `./main.sh` packs the files git tracks, plus untracked files that aren't ignored, so a ZIP download won't install. Clone the repository with `git clone` and run it from there.
- **`Beam <beam-name> is not reachable`.** The beam's SSH didn't answer after 15 tries. Check that it's still running with `tsh beams ls`, then retry.
- **`no Beam credentials` or `no hardware key agent socket`.** Setup found nothing to sign with. Install on a beam started with `tsh beams add`.
- **`could not install the python3 venv package`.** Setup needs apt and PyPI. Check that the beam can reach both, then retry.
- **`smoke test failed`.** The test commit didn't verify as the beam. The `git log` output after the error says why.
- **`beamsig: venv missing, run .../bin/setup.sh`.** Run `./bin/setup.sh` first, with Python 3.10 or later. `grpcio` 1.84 needs it.
- **`%G?` is `U`, or `beamsig` exits `3` with `UNTRUSTED TENANT`.** You have no CA for the commit's cluster. In a beam, `git log` fetches a `*.beams.run` cluster's CA the first time, so run it again. For other clusters, or offline, run `beamsig trust <cluster>` on a machine with network access.
- **`already pins other keys for <cluster>; refusing to replace them`.** The cluster serves a different CA now. Confirm the new fingerprint with its operator, delete the old `<cluster>.ca` file, and retry.
- **GitHub shows "Unverified".** Expected, because GitHub can't check SSH certificates. Use the extension.
- **The extension shows no panel.** Unsigned commits get none. In the DevTools console, a `beamsig` line with `anchored via` means the extension ran. If you hit GitHub's rate limit, add a token.

## Limitations

- **The owner isn't the signer.** Every signature names the person the beam acts for. They didn't sign it, and may not have reviewed the work.
- **Anything in the beam can sign as the beam.** The key agent asks for no PIN, touch or client authentication.
- **A signer can choose the validity window a verifier sees.** The beam's key never rotates. Only its certificate is reissued, so a signer can embed an older certificate for the same key. A claimed time can be backdated within the beam's lifetime, and forward-dated to the embedded certificate's expiry, about 12 hours on current Beams. For commits, the claimed time is the committer date, which the signer writes. A fix needs an RFC 3161 timestamp or a server-side audit anchor.
- **Every signature carries the owner's email address, permanently.**
- **No revocation.** A signature from a compromised beam keeps verifying.
- **beamsig signs in every repository in the beam, including ones you push to GitHub.**
- **The extension's robot proves nothing.** Anyone can draw any beam's robot, so only the verified panel counts.

## What's next?

- Push a beam's commits to GitHub through Teleport, with no token in the beam: [GitHub](https://www.beams.run/docs/connectivity/github/).
- `./bin/beamsig --help` lists every command, and `./bin/beamsig <command> --help` its flags.

## Development

Run the Python tests with Python 3.10 or later. They're offline and need no beam:

```sh
python3 -m venv venv
venv/bin/pip install -r requirements.txt pytest
venv/bin/python -m pytest
```

Run the extension tests with Node.js:

```sh
cd extension && npm install && npm test
```

The test CA in `fixtures/` comes from a public seed. Never pin it outside a test.
