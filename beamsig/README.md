# beamsig

Sign every commit an agent makes in a beam with that beam's Teleport certificate, and check the signature on any machine, long after the beam is gone.

An agent in a beam pushes to GitHub as the beam's owner, the person who started the beam, so GitHub can't tell you which beam wrote a commit. With beamsig, anyone holding the cluster's public CA can confirm which beam signed it. beamsig also signs files, and its browser extension shows beam signatures on GitHub.

**Install the client tools and sign in**

Beams is a [Teleport](https://goteleport.com) project and uses [official Teleport client tools](https://goteleport.com/download/client-tools/). Cluster: `example.beams.run`. Edit this example to use your cluster name. Add `--auth=passwordless` for a passkey, or `--user=you@example.com` for a password and MFA.

**Local terminal**

```sh
tsh version
tsh login --proxy='example.beams.run'
```

You also need:

- macOS or Linux. The beamsig scripts are bash.
- git, and Python 3.10 or later with the `venv` module, to verify signatures on your computer. On a Mac, the system `python3` is 3.9, so install a newer one with `brew install python`.
- Chrome, Edge, Brave, or Firefox 129 or later, for the GitHub extension.
- A running beam. Start one with `tsh beams add`.

**Warning:** beamsig signs commits in every repository in the beam, including ones you push to GitHub, and every signature carries the owner's email address for good. To sign only the commits you choose, install with `--no-autosign`.

## How it works

A beam's Teleport certificate names the beam, and its private key never leaves Teleport's key agent in the beam. beamsig asks that agent to sign and puts the whole certificate in every signature. A verifier needs only the signature, the signed bytes and the cluster's public CA, and a signature still verifies after its certificate expires. A verified signature says that a beam with this UUID, in this cluster, acting for this owner, signed these bytes with a certificate valid during this window.

## 1. Install beamsig on a beam

Clone the repository. `tsh beams ls` shows your beam's name in the **ID** column. Install beamsig on it from the `beamsig` folder:

**Local terminal**

```sh
git clone https://github.com/gravitational/teleport-toys.git
cd teleport-toys/beamsig
tsh beams ls
./main.sh <beam-name>
```

Setup installs packages from apt and PyPI, pins your cluster's CA, sets `~/.gitconfig`, and signs and verifies a test commit. It ends like this:

```text
beamsig is ready. Connect with: tsh beams ssh <beam-name>
Then: git commit, and git log will show the beam that signed.
Remove it with: ./main.sh <beam-name> --uninstall
```

Add `--no-autosign` after the beam name to sign only the commits you make with `git commit -S`. Tags aren't signed unless you use `git tag -s`.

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

Below the `Good "git" signature for beam-<uuid>@example.beams.run` line, git prints the delegation chain from cluster to owner to beam.

## 3. Verify a commit on another machine

Verifying needs no beam. Set up the verifier once in the `beamsig` folder, then verify a commit in any repository:

**Local terminal**

```sh
./bin/setup.sh
./bin/beamsig verify-commit <commit> -C path/to/my-repo
```

A good signature prints `VERIFIED`. The exit code is `0` verified, `2` not verified, or `3` untrusted cluster.

The first time you verify a commit from a `*.beams.run` or `*.beams.sh` cluster, beamsig fetches that cluster's CA over HTTPS and caches it. For any other cluster, or to verify offline, pin the cluster's CA first:

**Local terminal**

```sh
./bin/beamsig trust teleport.example.com
```

Confirm the fingerprint it prints with the cluster's operator.

## 4. See beam signatures on GitHub

GitHub labels every beam-signed commit **Unverified**, because it can't check SSH certificates. The beamsig extension verifies the signature in your browser instead. There's nothing to build:

- **Chrome, Edge or Brave.** Open `chrome://extensions`, turn on **Developer mode**, click **Load unpacked**, and choose the `extension` folder.
- **Firefox 129 or later.** Open `about:debugging#/runtime/this-firefox`, click **Load Temporary Add-on**, and choose `extension/manifest.json`. Firefox removes it when it restarts.

Open a beam-signed commit on github.com. A panel appears below GitHub's badge, headed with the beam's cluster and **Signed by beam**.

The extension's options page has these settings, which apply after you click **Save** and reload the GitHub tab:

- A GitHub token, to go past GitHub's limit of 60 requests an hour. For private repositories, use a fine-grained token with read-only **Contents** access, or a classic token with `repo` scope.
- A checkbox that turns CA discovery for `*.beams.run` and `*.beams.sh` clusters on or off.
- An **Additional CAs** box for another cluster's CA: paste the `~/.config/beamsig/trusted/<cluster>.ca` file that `./bin/beamsig trust <cluster>` writes.

## Troubleshooting

- **`Beam <beam-name> is not reachable`.** The beam's SSH didn't answer after 15 tries. Check that it's still running with `tsh beams ls`, then retry.
- **`could not install python3-venv with apt-get`.** Setup needs apt and PyPI. Check that the beam can reach both, then retry.
- **`Setup failed. Undo with: ./main.sh <beam-name> --uninstall`.** The lines above it say why. Fix the cause and install again, or run the printed command to remove beamsig. Uninstalling deletes the CAs pinned in `~/.config/beamsig/trusted`, including any you added by hand.
- **`UNTRUSTED CLUSTER`.** You have no CA for the commit's cluster. In the beam, `git log --show-signature` prints it; pin the cluster with `~/.beamsig/bin/beamsig trust <cluster>`. On your computer, `./bin/beamsig` prints it and exits `3`; pin it with `./bin/beamsig trust <cluster>`.
- **The cluster's CA changed.** `beamsig trust` says `already pins other keys`, or verifying says `not signed by the pinned CA` (or `cached CA`). Confirm the new fingerprint with the cluster's operator, and keep the old CA, which verifies older commits. Run `trust <cluster>` with `~/.beamsig/bin/beamsig` in the beam or `./bin/beamsig` on your computer. If it refuses, run the `curl` line it prints, then `trust` again. In the extension, paste the new CA from `https://<cluster>/webapi/auth/export?type=user` into the **Additional CAs** box, and don't click **Forget discovered CAs**.
- **The extension shows no panel.** Unsigned commits get none. In the DevTools console, a `[beamsig] checking commit` line means the extension ran. In Chrome, Edge and Brave, turn on the console's **Verbose** level to see it.

## Limitations

- **The owner isn't the signer.** They may not have reviewed the work.
- **Anything in the beam can sign as the beam.** The key agent asks for no PIN, touch or client authentication.
- **The signing time is the signer's claim.** A signer can backdate it within the beam's lifetime and forward-date it by up to about 12 hours. For commits, it's the committer date, which the signer writes.
- **No revocation.** A signature from a compromised beam keeps verifying.
- **A beam of another cluster verifies as well as one of yours.** Identify a beam by its cluster and UUID together, and use `--cluster` to require yours.

## What's next?

- Push a beam's commits to GitHub through Teleport, with no token in the beam: [GitHub](https://www.beams.run/docs/connectivity/github/).
- Sign a file in the beam with `~/.beamsig/bin/beamsig sign`, or several files in one attestation with `~/.beamsig/bin/beamsig attest`. Check them on any machine with `./bin/beamsig verify` and `./bin/beamsig verify-attestation <attestation> --subject-dir <folder>`, where `<folder>` holds the attested files. `./bin/beamsig --help` lists every command, and `./bin/beamsig <command> --help` its flags.
