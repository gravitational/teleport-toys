# Experiments

The scripts behind the findings in [`../REPORT.md`](../REPORT.md). They are
kept so the results can be reproduced, not as supported tooling: most of them
need a live Beam (the tbot identity file and Teleport's hardware key agent),
and several assume a Linux userland (GNU `date`, `setsid`).

Run them from the beamsig directory after `bin/setup.sh`. Each one finds the
beamsig root on its own, or from `BEAMSIG_HOME`.

| Script | Experiment |
|---|---|
| `inventory.py` | 1: decode the identity file, SSH extensions and X.509 OIDs |
| `watch-renewal.py`, `start-watch.sh` | 1: archive and diff every version of the identity file across tbot renewals |
| `dissect-sig.py` | 2: does an SSHSIG embed the full certificate? |
| `exp4-renewal.sh`, `exp4-driver.sh`, `start-exp4.sh` | 4: signed commits across certificate renewal and expiry |
| `negative-tests.sh` | 5: cases the verifier must reject |
| `cms-sign.py`, `exp6-cms.sh` | 6: CMS SignedData through the agent, and an `openssl cms -verify` matrix |
| `beamsig-gpgsm-shim.py` | 6: a gpgsm-compatible shim for `gpg.format=x509` |
| `multitenant-tests.sh` | 8: trust keyed by cluster, including cross-tenant spoofing |

`logs/` holds the captured output of each run. Identifiers, IP addresses and
fingerprints in the logs have been replaced with made-up ones. The CMS
artifacts experiment 6 produced are not kept: they were signed by a real
cluster and carried its details.

The negative and multi-tenant tests mint throwaway CA and user keys under
`exp5/` and `exp-multitenant/` in the beamsig root. Those directories are
ignored by git; never commit them.
