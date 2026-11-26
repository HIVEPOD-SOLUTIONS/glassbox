from glassbox_provenance.records import Signer, jcs, leaf_hash, new_record, pub_from_did, sign_record, verify_record


def test_jcs_matches_the_go_implementation_on_tricky_values():
    got = jcs({"b": 1, "a": [True, None, "x<y"], "n": 4.5, "big": 1e21, "small": 0.000001, "e": 1e-7})
    assert got == '{"a":[true,null,"x<y"],"b":1,"big":1e+21,"e":1e-7,"n":4.5,"small":0.000001}'


def test_jcs_escapes_and_ordering():
    assert jcs({"\U0001F600": 1, "￿": 2, "a\n": '"\\'}) == '{"a\\n":"\\"\\\\","\U0001F600":1,"￿":2}'
    assert jcs(100.0) == "100" and jcs(-0.0) == "0" and jcs(1.5e300) == "1.5e+300" and jcs(123456789012345680000.0) == "123456789012345680000"


def test_dev_did_matches_go():
    # Go: lib.DevSigner("api").DID starts with did:key:z6Mk and round-trips
    s = Signer.dev("api")
    assert s.did.startswith("did:key:z6Mk") and len(pub_from_did(s.did)) == 32


def test_sign_verify_tamper_and_leaf_hash():
    s = Signer.dev("api")
    rec = sign_record(new_record("donation.received", s.did, "don_1", {"amount": 500}), s)
    assert verify_record(rec) and leaf_hash(rec).startswith("sha256:")
    rec["body"]["amount"] = 501
    assert not verify_record(rec)
