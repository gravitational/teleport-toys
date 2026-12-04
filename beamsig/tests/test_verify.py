import pytest
from cryptography.hazmat.primitives.asymmetric import rsa

from beamsig import sshcert, sshcrypto, sshsig, verify
from beamsig.wire import Writer
from conftest import BEAM_ID, CA_FP, CLUSTER, INSIDE, fixture, fixture_path

SIG = fixture("sig-from-cert.sig")
MSG = fixture("msg.txt")


def check(anchors, sig=SIG, msg=MSG, **kw):
    kw.setdefault("namespace", "git")
    kw.setdefault("claimed_time", INSIDE)
    return verify.verify_sshsig(sig, msg, anchors, **kw)


def test_signature_embeds_a_beam_certificate():
    s = sshsig.parse(SIG)
    assert s.version == 1
    assert s.namespace == "git"
    assert s.hash_algorithm == "sha512"
    assert s.is_certificate
    cert = sshcert.parse(s.publickey)
    assert cert.key_id == f"bot-beam-{BEAM_ID}"
    assert cert.extensions["bot-name@goteleport.com"] == f"beam-{BEAM_ID}".encode()
    assert cert.extensions["teleport-route-to-cluster"] == CLUSTER.encode()
    assert cert.valid_principals == ["root", "beams", "-teleport-internal-join"]


def test_armor_round_trip():
    s = sshsig.parse(SIG)
    assert sshsig.parse(sshsig.armor(s.raw)).raw == s.raw


def test_verifies(anchors):
    att = check(anchors)
    assert att.ok
    assert att.beam_id == BEAM_ID
    assert att.bot_instance_id == "7d2a9c41-0e8b-4f63-b5d7-2a1c6e9f3b80"
    assert att.owner == "owner@example.com"
    assert att.roles == ["beam", "editor", "access", "auditor", "beam-user", f"bot-beam-{BEAM_ID}"]
    assert att.cluster == CLUSTER
    assert att.cluster_trust == "pinned"
    assert att.ca_fp == CA_FP
    assert att.warnings == []


def test_bare_key_has_no_identity(anchors):
    with pytest.raises(verify.VerifyError, match="bare public key"):
        check(anchors, sig=fixture("sig-from-key.sig"))


def test_tampered_payload(anchors):
    with pytest.raises(verify.VerifyError, match="does not match the payload"):
        check(anchors, msg=MSG + b"x")


def test_namespace_mismatch(anchors):
    with pytest.raises(verify.VerifyError, match="namespace mismatch"):
        check(anchors, namespace="beamsig.artifact.v1")


@pytest.mark.parametrize("when", ["before", "after"])
def test_claimed_time_outside_window(anchors, when):
    cert = sshcert.parse(sshsig.parse(SIG).publickey)
    t = cert.valid_after - 1 if when == "before" else cert.valid_before
    with pytest.raises(verify.VerifyError, match="outside the certificate"):
        check(anchors, claimed_time=t)


def test_no_claimed_time_is_a_warning_not_a_pass(anchors):
    att = check(anchors, claimed_time=None)
    assert any("no claimed time" in w for w in att.warnings)


def test_beam_id_mismatch(anchors):
    with pytest.raises(verify.VerifyError, match="beam id mismatch"):
        check(anchors, expect_beam_id="00000000-0000-0000-0000-000000000000")


def test_cluster_policy(anchors):
    assert check(anchors, expect_cluster=CLUSTER).ok
    with pytest.raises(verify.VerifyError, match="cluster mismatch"):
        check(anchors, expect_cluster="other.beams.run")


def test_unknown_ca_is_an_untrusted_tenant_not_a_bad_signature(mint):
    other = verify.TrustAnchor(blob=mint.pubkey_blob(mint.seeded_key("other CA")),
                               cluster="other.beams.run")
    with pytest.raises(verify.UnknownTenant) as e:
        check([other])
    assert e.value.cluster_claimed == CLUSTER
    assert e.value.beam_id == BEAM_ID


@pytest.mark.parametrize("tamper", ["payload", "certificate"])
def test_unknown_ca_and_tampered_is_a_bad_signature(mint, tamper):
    other = verify.TrustAnchor(blob=mint.pubkey_blob(mint.seeded_key("other CA")))
    sig, msg = SIG, b"tampered"
    if tamper == "certificate":
        raw = bytearray(sshsig.parse(SIG).raw)
        raw[raw.index(b"bot-beam-")] ^= 1  # the key id, inside the part the CA signed
        sig, msg = bytes(raw), MSG
    with pytest.raises(verify.VerifyError, match="signature is not intact") as e:
        check([other], sig=sig, msg=msg)
    assert not isinstance(e.value, verify.UnknownTenant)


def test_cluster_comes_from_the_pin_not_the_certificate(anchors):
    relabelled = [verify.TrustAnchor(blob=a.blob, cluster="other.beams.run")
                  for a in anchors]
    att = check(relabelled)
    assert att.cluster == "other.beams.run"
    assert att.cluster_claimed == CLUSTER
    assert any("treating 'other.beams.run' as authoritative" in w
               for w in att.warnings)


def test_unlabelled_pin_falls_back_to_the_claim_and_says_so(anchors):
    att = check([verify.TrustAnchor(blob=anchors[0].blob)])
    assert att.cluster == CLUSTER
    assert att.cluster_trust == "unlabelled"
    assert any("no cluster label" in w for w in att.warnings)


def test_discovered_anchor_is_reported_as_discovered(anchors):
    anchors[0].discovered = True
    att = check(anchors)
    assert att.cluster_trust == "discovered"
    assert any("discovered over HTTPS" in w for w in att.warnings)


def test_malformed_signature(anchors):
    with pytest.raises(verify.VerifyError, match="malformed SSHSIG"):
        check(anchors, sig=b"not a signature")


def test_malformed_embedded_certificate(anchors):
    s = sshsig.parse(SIG)
    broken = sshsig.build(s.publickey[:60], s.namespace, s.hash_algorithm,
                          s.signature)
    with pytest.raises(verify.VerifyError, match="malformed certificate"):
        check(anchors, sig=sshsig.armor(broken))


def test_sha1_rsa_is_refused():
    n = rsa.generate_private_key(65537, 2048).public_key().public_numbers()
    blob = Writer().string("ssh-rsa").mpint(n.e).mpint(n.n).bytes()
    sig = Writer().string("ssh-rsa").string(b"\0" * 256).bytes()
    with pytest.raises(ValueError, match="SHA-1"):
        sshcrypto.verify(blob, sig, b"msg")


class TestTrustAnchors:
    def test_export_line_carries_its_cluster(self):
        a = verify.load_trust_anchors([fixture_path("teleport-user-ca.txt")])
        assert [(x.cluster, x.fingerprint) for x in a] == [(CLUSTER, CA_FP)]

    def test_store_directory_labels_by_file_name(self, tmp_path):
        line = fixture("teleport-user-ca.txt").decode().split(" clustername")[0]
        (tmp_path / "other.beams.run.ca").write_text(line + "\n")
        a = verify.load_trust_anchors([str(tmp_path)])
        assert a[0].cluster == "other.beams.run"

    def test_explicit_label(self):
        a = verify.load_trust_anchors(
            [f"pinned.example={fixture_path('allowed_signers')}"])
        assert a[0].cluster == "pinned.example"

    def test_empty(self, tmp_path):
        with pytest.raises(verify.VerifyError):
            verify.load_trust_anchors([str(tmp_path)])
        assert verify.load_trust_anchors([str(tmp_path)], allow_empty=True) == []


class TestCurrentBeams:
    """Current Beams: beam-id@, a delegation@ chain, and a bot Key ID."""

    def test_fixture(self, anchors):
        att = check(anchors)
        assert att.beam_alias == "copper-kite"
        assert att.key_id == f"bot-beam-{BEAM_ID}"
        assert att.delegation_chain == [
            {"kind": "cluster", "name": CLUSTER},
            {"kind": "user", "name": "owner@example.com"},
            {"kind": "beam", "name": "copper-kite", "beam_id": BEAM_ID}]
        assert verify.chain_lines(att) == [
            f"cluster ({CLUSTER})",
            "└── user (owner@example.com)",
            "    └── beam (copper-kite)"]

    def test_beam_id_extension_must_agree(self, anchors, mint):
        key = mint.seeded_key("beam key")
        cert = mint.beam_certificate(mint.seeded_key("user CA"), key,
                                     beam_id_ext="00000000-0000-0000-0000-000000000000")
        with pytest.raises(verify.VerifyError, match="more than one beam"):
            check(anchors, sig=mint.sshsig_over(key, cert, MSG, "git"))

    def test_render_shows_the_attested_alias(self, anchors):
        text = verify.render(check(anchors))
        assert "beam alias           : copper-kite   (in the certificate)" in text
        assert f"cert Key ID          : bot-beam-{BEAM_ID}" in text

    def test_cert_owner(self):
        cert = sshcert.parse(sshsig.parse(SIG).publickey)
        assert verify.cert_owner(cert) == "owner@example.com"
        no_chain = sshcert.parse(sshsig.parse(fixture("sig-user-cert.sig")).publickey)
        assert verify.cert_owner(no_chain) == ""

    def test_without_a_chain_there_is_no_owner(self, anchors):
        """Even when the Key ID looks like one."""
        att = check(anchors, sig=fixture("sig-no-chain.sig"))
        assert (att.owner, att.beam_alias, att.key_id) == ("", "", "owner@example.com")
        assert verify.chain_lines(att) == [f"cluster ({CLUSTER})"]
        assert "the human the beam acts for" not in verify.render(att)

    @pytest.mark.parametrize("value", [b"!!!", b"CgQKAgo"])
    def test_malformed_delegation(self, value):
        with pytest.raises(ValueError):
            verify.parse_delegation(value)

    @pytest.mark.parametrize("value, chain", [
        (b"CgoKCAoBYRUAAAAA", [{"kind": "user", "name": "a"}]),        # then a 4-byte field
        (b"Cg4KDAkAAAAAAAAAAAoBYQ", [{"kind": "user", "name": "a"}]),  # after an 8-byte field
        (b"CgIKAA", [{"kind": "unknown"}]),                            # an empty user
        (b"CgcKBQoBYQoF", "truncated field"),                          # then a cut-off field
        (b"gYCAgICAgIABAAoFCgMKAXgKCQoHCgVhbGljZQ", "bad field key"),  # a key over 32 bits
    ])
    def test_delegation_like_the_extension(self, value, chain):
        """extension/test/run-tests.mjs checks the same values."""
        if isinstance(chain, str):
            with pytest.raises(ValueError, match=chain):
                verify.parse_delegation(value)
        else:
            assert verify.parse_delegation(value) == chain

    def test_delegation_round_trip(self, mint):
        chain = verify.parse_delegation(
            mint.delegation_chain("a@b.c", BEAM_ID, "x-y").encode())
        assert chain == [{"kind": "user", "name": "a@b.c"},
                         {"kind": "beam", "bot": f"beam-{BEAM_ID}",
                          "beam_id": BEAM_ID, "alias": "x-y"}]


def test_certificate_strings_are_made_printable(mint):
    key = mint.seeded_key("evil beam key")
    ca = mint.seeded_key("evil CA")
    exts = {"bot-name@goteleport.com": f"beam-{BEAM_ID}",
            "delegation@goteleport.com": mint.delegation_chain("own\ner", BEAM_ID, "a"),
            "teleport-route-to-cluster": "a\nb\x1b[0m\u202e"}
    cert = mint.certificate(ca, key, "own\ner", exts, INSIDE - 60, INSIDE + 60, b"e")
    sig = mint.sshsig_over(key, cert, MSG, "git")
    with pytest.raises(verify.UnknownTenant) as e:
        verify.verify_sshsig(sig, MSG, [], claimed_time=INSIDE)
    assert e.value.cluster_claimed == "a\\x0ab\\x1b[0m\\u202e"
    att = verify.verify_sshsig(sig, MSG, [verify.TrustAnchor(blob=mint.pubkey_blob(ca),
                                                             cluster="c.example")],
                               claimed_time=INSIDE)
    assert att.owner == "own\\x0aer" and att.cluster_claimed == "a\\x0ab\\x1b[0m\\u202e"
    assert "\x1b" not in verify.render(att) and "\n" not in att.owner


def test_role_names_are_made_printable(mint):
    """JSON decoding turns `\\u001b` into a real ESC after the cert-level escape."""
    key, ca = mint.seeded_key("evil beam key"), mint.seeded_key("evil CA")
    exts = {"bot-name@goteleport.com": f"beam-{BEAM_ID}",
            "teleport-roles": '{"roles":["a\\nGood \\"git\\"","\\u001b[8m",1]}'}
    cert = mint.certificate(ca, key, "x", exts, INSIDE - 60, INSIDE + 60, b"r")
    att = verify.verify_sshsig(mint.sshsig_over(key, cert, MSG, "git"), MSG,
                               [verify.TrustAnchor(blob=mint.pubkey_blob(ca), cluster="c.example")],
                               claimed_time=INSIDE)
    assert att.roles == ['a\\x0aGood "git"', "\\x1b[8m", "1"]


def test_cluster_policy_needs_a_labelled_anchor(anchors):
    with pytest.raises(verify.VerifyError, match="no cluster label"):
        check([verify.TrustAnchor(blob=anchors[0].blob)], expect_cluster=CLUSTER)


def test_truncated_ca_signature_is_a_verification_failure(anchors):
    s = sshsig.parse(SIG)
    cert = sshcert.parse(s.publickey)
    # cut the CA signature short, keeping the outer length consistent
    bad_sig = cert.signature[:10]
    blob = cert.signed_bytes + Writer().string(bad_sig).bytes()
    forged = sshsig.armor(sshsig.build(blob, s.namespace, s.hash_algorithm, s.signature))
    with pytest.raises(verify.VerifyError):
        check(anchors, sig=forged)


def test_a_certificate_that_never_expires(mint):
    key, ca = mint.seeded_key("forever beam"), mint.seeded_key("forever CA")
    cert = mint.certificate(ca, key, "x", {"bot-name@goteleport.com": f"beam-{BEAM_ID}"},
                            0, verify.FOREVER, b"f")
    att = verify.verify_sshsig(mint.sshsig_over(key, cert, MSG, "git"), MSG,
                               [verify.TrustAnchor(blob=mint.pubkey_blob(ca), cluster="c.example")],
                               claimed_time=INSIDE)
    assert att.valid_before == verify.FOREVER
    assert "forever" in verify.render(att)


@pytest.mark.parametrize("name, want", [
    ("sig-user-cert.sig", "not a beam identity"),
    ("sig-other-bot.sig", "not of the form beam-"),
    ("sig-host-cert.sig", "not a user certificate"),
])
def test_signer_must_be_a_beam(anchors, name, want):
    """Signed by the pinned CA, but by an ordinary user, a non-beam bot, or a
    host certificate that names the beam."""
    with pytest.raises(verify.VerifyError, match=want):
        check(anchors, sig=fixture(name))
