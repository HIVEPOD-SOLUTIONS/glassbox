# Proof of need

An applicant can attach a few documents to their case (a lease or rent notice, a letter from the landlord, a referral from a charity, anything that shows the
arrears or the income). The rule decides eligibility from what the applicant declared; the documents are what a reviewer looks at to judge whether it is true.
The software cannot tell a real lease from a good fake. It makes sure a person can look, and that looking is private and recorded.

## What is accepted

* PDF, PNG or JPEG only, recognised by the first bytes of the file, not by its name or the type the browser says (a program called `invoice.pdf` is refused).
* Up to 5 documents per case, 5 MB each, 15 MB in all.
* The name is only a label: the path is cut off and control characters are removed.

## Where it is kept and who can see it

* The file is encrypted with the vault key (AES-GCM, bound to the document id and the case id) before it leaves the API. Where the sealed bytes then go is a setting:
  **Postgres** (the default; table `case_evidence`, column `data_enc`) or **an S3 bucket** (`EVIDENCE_STORE=s3`, see below). Either way a dump of the database, or a copy of the bucket,
  holds ciphertext. The name, type, size and the sha256 of the file as uploaded are always in the database in the clear; the sha256 lets a reviewer tell if a file was swapped.
  Documents made before S3 was switched on stay where they are and keep opening: both kinds work side by side.
* Never on the public log or in any signed record.
* Only staff with the reviewer, programme lead or admin role can open a document (`GET /v1/cases/{id}/evidence/{eid}`). Each opening is written to the staff audit log
  (`evidence_viewed`, who and which case and document), never the content.
* The applicant sees the names and sizes of what they attached, never the contents again, and can remove a document until a payment has been made for the case.

## Keeping the files in S3

Postgres holds about the size of every upload, plus its backups. S3 keeps the database small, and storage there is cheap.

* `EVIDENCE_STORE=s3`, `EVIDENCE_S3_BUCKET=<bucket>`; optional `EVIDENCE_S3_PREFIX` (default `evidence/`) and `EVIDENCE_S3_REGION`.
* The object key is `<prefix><charity id>/<document id>`. The object is the sealed file; the database row (`storage='s3'`, `storage_key`) says where it is.
* A failed upload to the bucket stores nothing and answers 502; if the row cannot be written after the object was, the object is deleted again. Removing a document deletes its
  object. A delete that fails leaves a sealed, unreferenced object and is logged.
* Set the bucket up private: Block Public Access on, default encryption on, a policy that denies non-TLS requests, and a lifecycle rule that aborts incomplete multipart uploads.
  The API's AWS role needs `s3:PutObject`, `s3:GetObject` and `s3:DeleteObject` on `arn:aws:s3:::<bucket>/evidence/*`, and `s3:ListBucket` on the bucket (the start-up check).
  A start-up check that cannot reach the bucket logs a warning and does not stop the API.

## Settings

* `EVIDENCE_REQUIRED_TO_APPROVE=1`: a reviewer cannot approve a held case until at least one document is attached (declining never needs one). Off by default.

## Staff screens

On the dashboard, the Cases table shows how many documents each case has, with a View button; the review queue says how many are attached. Reviewers are told (see
notifications.md, event "Proof is added to a case waiting for review") when proof arrives for a case that is waiting on them, once per case.

## Calls

Applicant, with `X-Access-Token`: `GET` and `POST /v1/applications/{id}/evidence` (the body is `{"name": "...", "data": "<base64>"}`),
`POST /v1/applications/{id}/evidence/{eid}/remove`. Staff: `GET /v1/cases/{id}/evidence` and `GET /v1/cases/{id}/evidence/{eid}`.

## What this does not do

* It does not check that a document is genuine, current, or about this person. A reviewer does, with the process the charity defines (a call-back, the landlord,
  a partner organisation).
* It does not scan files for malware. They are never opened by the server, are shown to staff only as a download, and are limited to three types.
* It is an optional step for the applicant unless `EVIDENCE_REQUIRED_TO_APPROVE` is on.
