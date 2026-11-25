from glassbox_provenance.cli import digest_dir


def test_digest_is_stable_and_content_sensitive(tmp_path):
    (tmp_path / "a.bin").write_bytes(b"weights")
    first = digest_dir(tmp_path)
    assert first == digest_dir(tmp_path)
    assert first.startswith("sha256:")
    (tmp_path / "a.bin").write_bytes(b"weights!")
    assert digest_dir(tmp_path) != first
