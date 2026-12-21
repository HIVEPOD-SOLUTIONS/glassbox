# The message reader (intake)

On the Apply page an applicant can write what is happening in their own words ("I earn $200 a month, we are two months behind, we owe $240, there are four of us").
When they press Continue, a small reader finds the numbers the rent rule uses and fills them into the next step. **The applicant still checks and confirms every
number; only then does a case exist and the rule run.** The reader decides nothing, saves nothing and cannot pay anyone.

## How it works

```
Apply page  --text-->  API  /v1/intake/suggest  --text-->  intake service  (rule-based reader)
   ^                    (rate limit, 2,000 characters)            |
   |                                                              v
   +------ the facts found, each range-checked  <----------  facts + what is missing   (+ a receipt on the log, if switched on)
```

* **`POST /v1/intake/suggest {"text": "..."}`** (public, services/api/intake.go). It answers 400 for an empty or over-long text (2,000 characters), 429 after 30 reads an
  hour from one client, 404 when no reader is set up, and 503 when the reader cannot answer. It passes on only the four known facts, each inside sane bounds; anything
  else the reader says is dropped. It never stores or logs the text. The 503 says nothing about why.
* **The intake service** (agents/glassbox_agents/intake_service.py) runs next to the others in the compose file (`intake`, the same image as the payout agent). It is
  reachable only inside the compose network, answers only to callers holding `INTERNAL_TOKEN`, and has no database, no gateway token and no way to pay. It keeps nothing.
* **The reader is the built-in one** (`HeuristicExtractor` in agents/glassbox_agents/model.py): a fixed set of rules, no language model, nothing sent anywhere. It finds
  phrases like "two months behind", "income of $200", "we owe $240", "household of 4". Anything it cannot find is left blank, and the page says which, so the applicant
  fills it in. Numbers written as words are understood up to twelve.
* **A different reader cannot be switched on by accident.** The service ignores `MODEL_*` settings unless `INTAKE_READER=model` is set on purpose. With a model the
  applicant's text would leave the server, which is why it is off.
* **The Apply page** (web/src/app/apply/page.tsx) calls it only when the API says it is available (`intake: true` from `/v1/charity`). If the call fails for any reason,
  the applicant goes on to the form with nothing pre-filled and a short note. Nothing about applying depends on it.

## Settings

| Where | Setting | Meaning |
|---|---|---|
| API | `INTAKE_URL` | Where the service is (`http://intake:8090`, set in the compose file). Unset, the reader is off and the Apply page asks for the numbers directly. |
| intake | `INTAKE_READER` | `builtin` (default) or `model` (a model chosen by `MODEL_NAME`, `MODEL_BASE_URL`, `MODEL_DIGEST`; the text then goes to that model). |
| intake | `INTAKE_RECEIPTS` | `off` (default) or `on`: every read leaves a signed receipt on the public log. |
| intake | `GLASSBOX_INFERENCE_KMS_KEY` | With receipts on: the KMS key that signs them (with `GLASSBOX_KEY_PROVIDER=aws-kms`). |
| intake | `CHARITY_DID` | The charity's DID for the receipts. Optional: it is read from the API's `/v1/charity` when unset. |
| intake | `INTERNAL_TOKEN` | What callers must present. The same one the API holds. |

## Receipts (switching them on)

With `INTAKE_RECEIPTS=on` each read is recorded as an `inference.receipt` on the public log: hashes of the prompt and of the answer, the reader's name and digest, and the
code version. **Never the text.** A read whose receipt cannot be logged is refused (the page then asks for the numbers directly), so there is never a read without its receipt.
The Models page lists them under "Built-in message reader (rules, not a model)": they are marked unattested, which is true: they prove which code ran, not that any hardware did.

You need a signing key for the intake service and the log has to accept records from it. In the AWS console's CloudShell (account 264632269056, region us-east-1):

1. Create the key and an alias:
   ```
   KEY=$(aws kms create-key --region us-east-1 --key-spec ECC_NIST_EDWARDS25519 --key-usage SIGN_VERIFY --description "Glassbox: signs the intake reader's receipts" --query KeyMetadata.KeyId --output text); echo $KEY
   aws kms create-alias --region us-east-1 --alias-name alias/glassbox-inference --target-key-id $KEY
   ```
2. Let the server's role use it (the role is `glassbox-server`):
   ```
   aws iam put-role-policy --role-name glassbox-server --policy-name glassbox-inference-key --policy-document '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["kms:Sign","kms:GetPublicKey","kms:DescribeKey"],"Resource":"arn:aws:kms:us-east-1:264632269056:key/'$KEY'"}]}'
   ```
3. Get the key's DID (it is public). On a machine with the repository and AWS access:
   ```
   cd lib && GLASSBOX_KEY_PROVIDER=aws-kms AWS_REGION=us-east-1 go run ./kms/cmd/keyctl did --key alias/glassbox-inference
   ```
4. On the server, in `~/glassbox`, tell the log to accept `inference.receipt` from that DID, and switch receipts on:
   ```
   DID='did:key:...'     # the answer to step 3
   sed -i "s|^LOG_ALLOWED_SIGNERS=.*|&,${DID}=inference.receipt|" .env.vm
   printf 'INTAKE_RECEIPTS=on\nGLASSBOX_INFERENCE_KMS_KEY=alias/glassbox-inference\n' >> .env.vm
   ```
   `GLASSBOX_KEY_PROVIDER=aws-kms` and `AWS_REGION` must already be in `.env.vm` (they are, for the other services). Then recreate the log and the intake service
   (the compose command is in the runbook; the log keeps its data).
5. Check: `docker compose ... logs intake` says `receipts: on`; make a read on the Apply page; the log then has an `inference.receipt` whose subject starts `intake_`,
   and the Models page shows the built-in reader with one receipt more.

To go back, set `INTAKE_RECEIPTS=off` (or delete the line) and recreate `intake`. To switch the whole reader off, remove `INTAKE_URL` from the `api` service.

## Privacy

* The text goes browser, API, intake service, and stays in memory for the length of the read. No row, file or log line holds it. The service's own log lines say only
  that a read happened, how many characters it had and how many facts were found; a test checks that names and numbers from the text never reach them.
* The text may contain personal details. The applicant is told on the page not to include ID numbers or bank details. With the built-in reader none of it leaves the server.
* A receipt holds a hash of the prompt (which contains the text). That does not reveal it, but someone who already knows the exact text could confirm it was read.
  If that matters, leave receipts off.

## What it does not do

* It does not understand every way of saying things: anything it misses is left blank for the applicant. It does not read other languages (the page works as before).
* It does not check that what a person writes is true. The applicant confirms the numbers; proof of need is a separate step ([evidence.md](evidence.md)).
* The agent's older path (the intake agent saving a draft through the gateway with `facts.save_draft`, and texting the applicant) is unchanged and still used by the demo.
  The Apply page does not use it, because no case exists before the applicant confirms.

## Tests

`agents/tests/test_intake_service.py` (what it reads, who may ask, limits, receipts, privacy of the log, which reader), `services/api/intake_test.go` (the endpoint, limits,
what gets through, failures), and the web tests next to `web/src/lib` for the page's pre-fill logic.
