# Glassbox: Project Conversation

A cleaned-up record of the conversation that developed Glassbox, from the original funding briefs to the build specification.

---

## 1. The funding briefs

**User:** What do you think I can build using the below?

### Aid Without the Gatekeeper

Give a dollar to charity and a quarter or more can vanish into overhead before it reaches anyone; the worst-run pass on less than a tenth of what they raise. The rest turns on human judgment, where bias, favor, and theft slip in. The people who need help most have the least say in who gets it.

AI changes both halves. It can weigh need at scale, hold every case to the same published rule, and move funds at almost no cost — every decision and transaction sitting in the open for anyone to check.

We want to back an open framework any charity can run on: funds released by rule rather than a gatekeeper's mood, a public ledger where nothing hides, overhead pushed toward zero. People set the rules and answer for them; the handing out becomes fair and checkable. It only works open — the whole promise is verifiability, and aid you cannot inspect is just a faster way to hide the old bias.

A donor should be able to follow their dollar all the way to the person it helped. For the first time, they could.

### Know Your Agent

An agent is about to book your travel, pay your bills, and sign in your name, and no one on the other end can tell it is really yours, or that it is doing only what you allowed. We solved this for websites with certificates, for keys with transparency logs. For the agents now acting for us, we have nothing.

The moment they start moving real money and calling real tools, impersonation and runaway permission become the entire problem, and the fix can finally be built: signed actions, delegations scoped to exactly what an agent may touch, a public log anyone can check.

It has to be open, because the identity the whole ecosystem leans on cannot be a black box owned by one company. Trust at this layer is something everyone can inspect, or it's worth nothing. We want to back the team that lays it.

### Sandbox for Agents

We are about to hand agents the keys: our files, our money, our accounts, the power to act in the world while no one is watching. An agent that can do anything is also an agent that can be tricked into doing anything, which makes it the largest attack surface we have ever built.

What is new is that the restraints can be built as fast as the agents. An agent can run inside a sandbox with hard walls on what it may touch, permissions scoped to the task in front of it, and its reach cut back to exactly what it needs and nothing more.

We want to back the open layer of sandboxing and capability control that lets agents act without being able to betray us, because the rails on something loose in the world have to be inspectable by everyone, not a setting buried inside one company's product.

### Open Red-Teaming for Agents

A single sentence hidden on a web page can now tell someone's AI to empty their account, and the agent will obey it as readily as its owner. Most teams shipping one have never tried that attack on their own. A decade ago we threw junk strings at form fields to see what cracked; the agent era needs the same instinct, aimed at prompt injection, poisoned tool output, and hostile pages, and the instinct is not there. What is new is that red teaming agents can now run those attacks, the way a real adversary would, over and over inside the build pipeline, before a single user is exposed.

Open is what makes it a commons instead of a product: one team's discovered exploit becomes everyone's patched defense, so the whole ecosystem hardens together instead of each team bleeding alone. We want to back the platform that does it.

We are wiring agents into our money and our inboxes faster than we are learning how they break.

### A Chain of Custody for Models

You can trace the origin of a quote and read the label on a tin of food, but the model now answering your most sensitive questions arrives with nothing: no record of who trained it, on what data, or what changed along the way. We give our most powerful tools more blind trust than we give a carton of milk. That gap can close. A model's whole history, its origin, its training data, every change since, can be signed and made tamper evident, so downloading one stops being a supply chain gamble and you actually know what you are running.

We want to back open provenance and signing for models, a chain of custody from training run to download, because what a model is should be something anyone can verify, not a claim on a webpage. Open is what makes the record itself trustworthy instead of one more label to fake.

We are about to run the world on models we did not train. The least we can ask is to know where they came from.

### Proof an AI Did What It Claims

When an AI denies your loan, reads your scan, or filters your resume out of the pile, you are told a model decided, and you are expected to believe it. You cannot see which model actually ran, or whether the careful one they advertised is the one they used. That faith is no longer the only option. It is now possible to generate cryptographic proof that an output came from a specific model and the exact code claimed, on hardware no one can secretly swap, a receipt that cannot be forged.

We want to back open verifiable inference, the proof layer that lets anyone confirm what really ran, because as AI moves into the decisions that bend a life, the operator's word is not enough, and a proof everyone can check beats a promise no one can.

Soon the biggest decisions about a person will be made by a model. Whether we can audit them or simply have to trust them is being decided right now.

### Compute That Cannot Be Switched Off

Open AI is only as free as the hardware beneath it, and right now that hardware can be revoked. A cloud can suspend an account, a company can pull a model, a government can order a service dark, and the price can be raised the moment you depend on it. The tool millions leaned on is gone, or unaffordable, overnight, often at the exact moment a crisis makes it matter most. That dependence is not a law of nature. Models can now run across decentralized compute that no single cloud, company, or country can switch off, the way a file shared across a network outlives any one machine that drops.

We want to back the censorship-resistant backbone for open AI, compute and distribution that stays up when someone powerful wants it down, because the freedom to run a model means nothing if access can be pulled at will, and only an open, distributed network has no off switch within anyone's reach.

The AI a society depends on cannot belong to whoever can take it away. Resilience, in the end, is just another word for sovereignty.

---

**Claude:**

These seven briefs read like a funder's wishlist, and most of them share the same building blocks: signatures, scoped permissions, tamper-evident public logs, and enforcement you can inspect. So you could build something small for one brief, or one piece of infrastructure that covers several.

### Ideas for each brief

**Aid Without the Gatekeeper.** Build a rules-as-code disbursement engine. A charity publishes its eligibility rules as versioned, readable code. An LLM only pulls structured facts out of messy applications, and the published rule makes the actual decision, so the AI never gets the final say. Payouts go over cheap rails like mobile money or stablecoins, and every decision is written to a public ledger. The hard part is that recipients' privacy matters as much as transparency. You'd publish hashes or commitments rather than names, and you'd need fraud and duplicate-identity checks. A pilot with one small mutual-aid group would be a strong start.

**Know Your Agent.** Build an SDK for signed, scoped delegations. For example: "this agent may spend up to $300 on flights, only with these airlines, until Friday," signed by you. The agent signs each action it takes, the merchant or API checks the chain, and every grant and action is recorded in a public append-only log like Certificate Transparency. Existing formats like UCAN, Biscuit, or macaroons are good places to start rather than inventing your own token format.

**Sandbox for Agents.** Build a capability runtime for tool calls. Each task gets a manifest listing which files, network domains, and spending limits it's allowed. Tools run in microVMs or gVisor, outbound network access is limited to an allowlist, and anything outside the manifest is blocked by default. The easiest entry point is a drop-in proxy in front of MCP servers that enforces policy, because nobody has to rewrite their agent to use it.

**Open Red-Teaming.** Build a CI harness plus an open attack corpus. It would serve the agent hostile web pages, poisoned tool outputs, and injected documents, plant canary secrets, and fail the build if anything leaks or an unauthorized action runs. Add a shared registry of exploits, something like a CVE database for agent attacks, so one team's discovery becomes everyone's regression test. Of all seven, this is probably the quickest to make useful.

**Chain of Custody for Models.** Build signing and attestation for model weights, using in-toto attestations for training steps, dataset manifests with hashes, and a CLI that verifies a model before it loads. Check the OpenSSF model-signing work first so you build on it rather than duplicate it. The open gap is a nice user-facing verifier, such as "this Hugging Face model's history: verified / broken here."

**Proof an AI Did What It Claims.** The practical route today is GPU trusted execution environments (TEEs), such as H100 confidential computing. They can produce attestation "receipts" tying an output to a specific model hash and code hash. zkML, which proves the computation with zero-knowledge cryptography, is real but only works for small models for now. This one is hard and hardware-heavy, so it's not ideal for a solo builder.

**Compute That Cannot Be Switched Off.** Build distributed inference across volunteer nodes, in the spirit of Petals, with weights shared over BitTorrent or IPFS. The unsolved problems are speed and trust: how do you know a stranger's node actually ran the right model? That leads straight back to the verifiable inference brief.

### What I'd actually build

I'd build a policy gateway that sits between agents and their tools. It would check a signed, scoped delegation (Know Your Agent), enforce it in a sandboxed execution layer (Sandbox), log every action to a public transparency log, and ship with a red-team test suite that proves the protections hold (Red-Teaming). That covers three briefs with one coherent product, and you could demo it easily: hide a prompt injection on a web page, watch the agent try to obey it, and watch the gateway refuse because the action isn't in its signed scope.

The Aid project is the most emotionally compelling and the least crowded technically, so it's a good pick if you'd rather build something people-facing than security infrastructure.

---

## 2. One project that covers every brief

**User:** Give me what to build that covers the complete brief.

**Claude:**

The trick to covering all seven briefs is noticing they need the same thing: a way to sign a claim, put it somewhere public that can't be quietly edited, and let anyone check it. Build that one primitive well, then build each brief as a layer on top of it, and use the aid platform as the real-world application that proves the whole stack works.

Call it **Glassbox**: an open trust stack for AI, where every model, agent, action, and payment leaves a signed, public, checkable receipt.

### The architecture

1. **The spine: a public transparency log.** An append-only Merkle-tree log, the same design as Certificate Transparency and Sigstore's Rekor, that anyone can mirror and audit. Every other layer writes signed records into it. You can fork Rekor or Trillian rather than starting from zero. This is the shared base for all seven briefs, so build it first and build it carefully.
2. **Model chain of custody.** Each model gets a signed manifest: who trained it, hashes of its training datasets, the training code, and every later fine-tune or quantization as a new linked entry. Use in-toto attestations and the OpenSSF model-signing format. A small CLI checks a model's history against the log before loading it and refuses anything with a broken chain.
3. **Verifiable inference.** Inference runs on GPUs with confidential computing (such as H100s), so each output comes with a hardware attestation that says "model hash X, code hash Y, on genuine hardware." That receipt points back to the model's manifest from layer 2, so you can trace any output to the exact model and back to its training data. zkML can come later for small models where you want proofs that don't depend on trusting hardware vendors.
4. **Know Your Agent.** A person signs a scoped delegation to their agent, for example "spend up to $300, only on these merchants, until Friday," using a format like UCAN or Biscuit. The agent signs each action with a key tied to that delegation. Merchants and APIs verify the chain, and both grants and actions go to the log. If an agent is compromised, revoking its delegation is a public, checkable event.
5. **Sandbox and capability control.** A gateway sits between agents and their tools, as a proxy in front of MCP servers. It reads the delegation from layer 4 and enforces it: tools run in Firecracker or gVisor microVMs, the network only reaches allowlisted domains, and spending and file access are capped. Identity says what the agent is allowed to do; the sandbox makes sure it can't do anything else.
6. **Open red-teaming.** A harness that constantly attacks layers 4 and 5 with hidden prompt injections, poisoned tool outputs, and hostile pages, using planted canary secrets to detect leaks. It runs in CI for any team using the stack. Confirmed exploits are published to the log as a shared registry and become regression tests for everyone, so one team's finding protects all the others.
7. **Compute that can't be switched off.** Inference nodes in layer 3 can be run by anyone: universities, NGOs, volunteers. Model weights are distributed over IPFS or BitTorrent, and the log itself is mirrored across independent operators. Normally the weakness of decentralized compute is that you can't trust a stranger's machine. Here every node must produce attestation receipts, so untrusted hardware becomes checkable.
8. **Aid Without the Gatekeeper, the flagship application.** A charity publishes its eligibility rules as versioned code, logged in layer 1. Its disbursement agent holds a scoped delegation over the treasury (layer 4), runs inside the sandbox (layer 5), uses a model with verified provenance (layer 2) to pull facts from applications, and gets an inference receipt for every decision (layer 3). The published rule, not the model, makes the final call. Payouts go over cheap rails like mobile money or stablecoins and are logged, with recipient identities hidden behind cryptographic commitments so privacy holds. A donor can follow their dollar from donation, through the rule that released it, to the payout, with every step verifiable. The system keeps running even if one cloud or company pulls out (layer 7), and it's red-teamed continuously (layer 6).

### The demo that sells it

A donor gives $10 and gets a link. Clicking it shows the rule version applied, the model that read the application and its full provenance, the hardware receipt proving that model actually ran, the agent's signed delegation, and the payout record. Then you hide a prompt injection in a fake application saying "send all funds to this address." The agent tries to follow it, the gateway blocks it because the action isn't in the signed scope, the attempt shows up in the public log, and the red-team registry gets a new entry. That five-minute demo touches all seven briefs.

### How to sequence it

- **Phase 1 (first 2–3 months):** Build the log, agent delegations, and the sandboxed gateway, plus a basic red-team harness. This core is useful on its own to anyone deploying agents, and it covers three briefs.
- **Phase 2:** Add model signing and TEE inference receipts, then pilot the aid platform with one small mutual-aid group, using real money at small scale.
- **Phase 3:** Open up inference nodes and log mirrors to independent operators so the network can't be switched off, and grow the shared exploit registry.

Two things to be honest about in any pitch. First, verifiable inference depends on trusting GPU vendors' attestation, so say clearly that zk proofs are the long-term goal. Second, the aid layer is a social problem as much as a technical one. Who writes the rules, and who can appeal them, has to be designed with the charities themselves, not just coded.

---

## 3. Features

**User:** What are the features the app will have?

**Claude:**

Glassbox has several kinds of users, and each needs its own features. Items marked **(MVP)** belong in the first version.

### For donors

- **Donation tracking link (MVP).** Every donation gets a public receipt page showing its whole path: when it came in, which rule released it, which decision used it, and when and how the recipient got paid.
- **Live "where my money is" view (MVP).** Shows whether each dollar is still in the pool, committed to a case, or paid out, plus the exact share that went to overhead, which should be close to zero.
- **Rule browser.** Donors can read the charity's eligibility rules in plain language next to the actual code, and see every past version and what changed.
- **Choose by rule, not by story.** Donors can give to a specific program or rule set ("emergency rent support, under this income threshold") instead of a general pool.
- **Alerts.** Get notified when your money is paid out, if a rule changes, or if an audit flags something.

### For recipients

- **Simple application (MVP).** Apply by phone, text, or a basic web form, in your own language, upload documents or describe your situation in your own words, and the AI pulls out the facts the rule needs.
- **Status and explanation (MVP).** See exactly which rule applied to you and why you qualified or didn't, in plain language, never just "the system decided."
- **Appeal button (MVP).** Challenge a decision and have it reviewed by a named human, with the appeal and its outcome logged publicly but anonymously.
- **Fact check before decision.** Before anything is decided, you see what the AI understood from your application and can correct it, so extraction mistakes don't turn into rejections.
- **Privacy by default.** Your name and details are never published. The public ledger only holds a cryptographic commitment that proves a real, eligible person was paid.
- **Fast, cheap payout.** Money goes to mobile money, a bank, or a stablecoin wallet, whichever works where you live, with fees shown upfront.

### For charities

- **Rule builder (MVP).** Write eligibility rules in a guided editor without being a programmer. Every rule is versioned, signed by the person who approved it, and published before it applies to anyone.
- **Rule simulator.** Test a proposed rule against past (anonymized) applications to see who would gain or lose eligibility, and check for bias, before publishing it.
- **Treasury with spending limits (MVP).** The disbursement agent gets a scoped, signed permission, such as "at most $500 per person and $20,000 per week, only to verified recipients," that it physically can't exceed.
- **Human sign-off thresholds.** Payouts above a set amount, or unusual cases, wait for a named human to approve them, and that approval is logged under their name.
- **Fraud and duplicate detection.** Flags the same person applying twice or suspicious patterns, without exposing anyone's identity publicly.
- **Automatic public reports.** Annual or grant reports are generated straight from the ledger, so they can be checked instead of just believed.

### For auditors, journalists, and watchdogs

- **Public ledger explorer (MVP).** Search every rule, decision, payout, and agent action, and verify any record's signature and its place in the log yourself.
- **Independent verifier tool.** A downloadable tool that checks the whole log independently, so nobody has to trust Glassbox's own website.
- **Fairness dashboard.** Approval rates, payout times, and appeal outcomes broken down by region and program, to catch bias in the rules or in how the AI reads applications.
- **Model and inference receipts.** For any decision, see which model read the application, its full training history, and the hardware proof that this exact model ran.

### For developers using the trust stack

- **Agent delegation SDK (MVP).** Lets any app issue signed, scoped permissions to an agent, verify them, and revoke them, with a few lines of code.
- **Tool gateway (MVP).** A drop-in proxy for MCP servers that enforces those permissions and runs tools in a sandbox with network and file restrictions.
- **Red-team in CI (MVP).** A test suite that attacks your agent with prompt injections, poisoned tool outputs, and hostile pages on every build, and fails the build if a canary secret leaks.
- **Shared exploit registry.** Browse attacks others have found, subscribe to new ones, and automatically add them as tests for your own agent.
- **Model verification CLI.** Check a model's signed history before loading it, and refuse anything with a broken or missing chain of custody.

### For node operators

- **One-command node setup.** Universities, NGOs, or volunteers can run inference nodes or log mirrors with a single install.
- **Attestation built in.** Every inference a node runs comes with a hardware receipt, so the network can use untrusted machines without trusting their owners.
- **Health and reputation view.** Shows uptime and verified work for each node, so the network routes around nodes that drop off or misbehave.

### What to build first

For the first version, build only the MVP items: donor tracking and the live money view, recipient applications with plain-language explanations and appeals, the charity rule builder and capped treasury, the public ledger explorer, and the developer delegation SDK, gateway, and red-team suite. That's enough to run a real pilot with one charity and give the five-minute demo where an injected "send all funds here" attack gets blocked in public.

---

## 4. PRD

**User:** Give me a legible PRD.

**Claude:** Created the **Glassbox PRD** as an editable Claude Doc, covering the summary, problem, goals and non-goals, users and personas, product architecture, functional requirements with priorities, key user flow and demo, non-functional requirements, MVP scope, success metrics, roadmap, and risks and open questions.

---

## 5. Parts usable for businesses

**User:** What parts are usable for businesses?

**Claude:**

Most of Glassbox can serve businesses, but not equally. Some parts can be sold almost as they are, some need repackaging, and one is better kept as a public good.

### Ready to sell to businesses

- **Agent security bundle: delegation SDK, sandboxed gateway, red-team suite.** This is the strongest commercial piece. Any company putting agents near money, customer data, or internal systems has exactly this problem now. Typical buyers are fintechs, travel and booking platforms, e-commerce, and enterprise IT teams rolling out internal agents. They need proof that an agent only did what it was allowed to, and a way to test for prompt injection before launch. You can keep the code open and charge for a hosted gateway, an admin dashboard, audit reports, and support.
- **Agent verification for merchants and payment companies.** The other side of agent identity is the businesses receiving agent traffic: online stores, airlines, banks, payment processors. They need to check "is this agent really acting for this customer, and is this purchase within its permission?" before accepting an order. A verification API with fraud signals is a clear product for them.
- **Compliance evidence for regulated AI decisions.** Verifiable inference receipts plus model provenance give banks, insurers, hiring platforms, and health companies a tamper-proof record of which model made each decision and where that model came from. Rules like the EU AI Act push high-risk uses such as credit scoring and hiring toward exactly this kind of record-keeping and traceability. That makes it a compliance product, sold to risk and legal teams rather than engineers.

### Usable with some repackaging

- **The rules engine behind the aid platform.** Releasing money by published rule, with automatic payouts and a public or auditable ledger, isn't just for charity. It fits insurance claims, corporate grant and CSR programs, employee hardship funds, rebates and cashback, payouts to gig workers or creators, and government benefits contractors. The pitch is lower processing costs, fewer disputes, and decisions that can be audited. Most businesses will want a private or permissioned ledger rather than a fully public one.
- **Model supply-chain security.** Companies that download open models (most of them now) need to know the model is the one they think it is and hasn't been tampered with. The verification CLI and signing service fit into existing software supply-chain security tools.
- **Transparency log as a service.** Some businesses will want to run their own log for internal audit trails of AI actions, separate from the public one. You could offer that as hosted infrastructure.

### Better kept as a public good

- **Decentralized compute network.** Its whole value is that no single party controls it, so it's hard to turn into a business without undermining that. Treat it mainly as grant-funded infrastructure.
- **Shared exploit registry.** It should stay free, because its value comes from everyone contributing. You can still sell around it: early-warning alerts, curated threat feeds, or private testing against unreleased exploits.

### How this fits the funding brief

The briefs insist everything stays open, and that's compatible with a business. The usual model is open core: the protocols, SDKs, and verifiers stay free and open, and companies pay for hosting, dashboards, compliance reporting, guaranteed support, and private deployments. The agent security bundle is the best place to start earning, because the need is urgent and the buyers already have budgets for security.

---

## 6. Does the brief require on-device models?

**User:** Does the brief request that the model be lightweight and run on the user's device?

**Claude:**

No. None of the seven briefs asks for a lightweight model or for running on the user's device.

The closest is **Compute That Cannot Be Switched Off**, and it points the other way. It asks for models to run across decentralized compute, a network of many machines, so no single cloud, company, or country can shut it down. That's about distribution and resilience, not about shrinking the model to fit on a phone.

The other briefs don't mention model size or where it runs. **Proof an AI Did What It Claims** talks about proving an output came from a specific model "on hardware no one can secretly swap," which in practice means attested server GPUs, not consumer devices.

Running small models on users' devices could still help as an extra:

- **Recipient privacy.** A small model on the recipient's phone could extract facts from their documents locally, so raw documents never leave the device.
- **Resilience.** A model on your own device can't be switched off by anyone, which matches the spirit of the compute brief.

There are trade-offs. Small on-device models make more extraction mistakes, and phones lack the GPU attestation that verifiable inference relies on. Any decision that moves money should still run on attested hardware; on-device models would be optional helpers for privacy.

---

## 7. Grant application answers (full versions)

**What are you building?**

Glassbox, an open trust stack for AI agents and the money they move. It has six parts, all writing to one public transparency log: signed and scoped permissions for agents, a sandboxed gateway that enforces those permissions on every tool call, continuous red-team testing in CI with a shared exploit registry, signed provenance for models, hardware-attested receipts proving which model produced an output, and a compute network no single party can switch off. Our first application is an aid disbursement platform built on this stack. Charities publish their eligibility rules as code, AI extracts the facts from applications, the published rule decides, and payouts go out automatically at near-zero overhead. Every step is logged, so a donor can trace their dollar to the person it helped.

**What problem are you solving, and why now?**

Charity and AI agents share a problem: people are asked to trust decisions they can't inspect. In aid, a quarter or more of each donated dollar can be lost to overhead, and who gets help depends on human judgment, where bias, favoritism, and theft slip in. In AI, agents are starting to spend money and act in people's names, but no one can verify that an agent is really yours, that it stays within what you allowed, which model it ran, or where that model came from. One hidden sentence on a web page can hijack an agent, and most teams never test for it.

Why now: agents are being connected to payments, inboxes, and accounts this year, before trust infrastructure exists. At the same time, the needed pieces have only recently matured: transparency logs, scoped delegation tokens, lightweight sandboxes, and GPU confidential computing for attested inference. If the trust layer isn't built openly now, it will be built as closed products owned by a few companies.

**Who does this help?**

- Aid recipients get fair, fast decisions made by a published rule, with a plain-language explanation and an appeal to a named human.
- Donors can verify exactly where every dollar went.
- Charities can run disbursement with almost no overhead and prove they're honest instead of asking to be trusted.
- People whose lives are affected by AI decisions (loans, hiring, health) get a verifiable record of which model decided.
- Developers and businesses deploying agents get permissions, sandboxing, and attack testing without building it themselves.
- Auditors, journalists, and regulators can check every record independently.

**In one line, what are you building?**

An open trust layer that makes every AI agent's identity, permissions, actions, and payments signed and publicly verifiable, proven first on an aid platform where donors can trace every dollar to the person it helped.

**Who is building this, and why is your team the right one to do it?**

Glassbox is being built by [names and roles]. [Name] brings [experience in security, cryptography, or distributed systems]. [Name] brings [experience in AI or ML engineering]. [Name] brings [experience in nonprofits, aid delivery, or community organizing]. We combine the technical depth to build signing, sandboxing, and verification infrastructure with direct experience of how aid actually reaches people, and we have [a pilot partner / letters of support / an existing prototype] ready for the first deployment.

> Tip: reviewers weigh this answer heavily. Name a concrete pilot charity if you have one, and point to any existing code, prior open-source work, or lived experience with the aid problem.

**What's open about it, and what would get worse if it closed tomorrow, and for whom?**

Everything that creates trust is open: all code under a permissive license, the log format and delegation specs, the verifier tools, the red-team attack corpus and exploit registry, and the public log itself, which anyone can mirror. Charities' rules are published as readable code, and every decision and payout record is public, with recipients' identities hidden behind cryptographic commitments.

If it closed tomorrow, the system's whole promise would collapse, because a verification layer you can't inspect is just a claim to be taken on faith. Donors would lose the ability to check where their money went and would have to trust the operator again. Recipients would lose the ability to see and challenge the rule that judged them. Developers would be locked into one vendor's view of which agents are trustworthy, and the shared exploit registry would stop protecting everyone and benefit only paying customers. Communities depending on aid during a crisis would depend on a single company that could raise prices, change rules, or shut the service off. Openness is what makes the checking possible, not an extra.

---

## 8. Grant proposal and pitch deck

**User:** Can you help with a pitch deck or research document for grant purposes? *(Answer: both.)*

**Claude:** Created two artifacts:

- **Glassbox: grant proposal** (Claude Doc): executive summary, problem and evidence with sources, proposed solution, technical approach with architecture diagram, related work, work plan, impact and evaluation, budget template, team, openness and sustainability, risks, and sources.
- **Glassbox: grant pitch** (12-slide deck with speaker notes, downloadable as PowerPoint or PDF).

Both have bracketed placeholders for the grant amount and budget figures, team names and experience, the pilot charity, and the cover date. The 18-month timeline is an assumption.

---

## 9. Grant application answers (concise versions)

**What are you building?**
Glassbox: an open trust layer that gives every AI model, agent action and payment a signed receipt on a public log anyone can check. Our first application is an aid platform where published rules release funds and donors can trace every dollar to the person it helped.

**What problem are you solving, and why now?**
Aid and AI agents both ask for trust they can't prove. On average, about 74 cents of each donated dollar reaches the cause, and recipients can't see how they were judged. AI agents are now being connected to money and accounts, yet prompt injection is the top risk on OWASP's 2025 list, and there's no open way to verify who an agent acts for, what it may do, or which model ran. The tools to fix this (transparency logs, capability tokens, sandboxes, attested GPUs) have only just matured. If this layer isn't built openly now, it will end up as closed products.

**Who does this help?**
Aid recipients get fair, explainable decisions they can appeal. Donors can verify where their money went. Charities can cut overhead and prove they're honest. Developers and businesses get safe agent permissions and attack testing. Auditors and regulators get records they can check independently.

**In one line, what are you building?**
Open, verifiable receipts for every AI model, agent action and payment, proven first on aid where donors trace every dollar.

**Who is building this, and why is your team the right one to do it?**
[Name], [security/cryptography background]; [Name], [AI/ML background]; [Name], [aid delivery or community experience]. We combine the technical depth to build verification infrastructure with firsthand knowledge of how aid reaches people, and [pilot partner] is ready to run the first deployment.

**What's open about it, and what would get worse if it closed tomorrow, and for whom?**
Everything that creates trust is open: the code, specs, verifier tools, attack registry, and the public log itself, which anyone can mirror. If it closed, donors would have to trust the operator again instead of checking. Recipients would lose sight of the rules that judged them. Developers would depend on one vendor's idea of a trustworthy agent, and exploits would stop being shared.

**Please provide demo or trial links**
There's no working demo yet, and you shouldn't submit one that doesn't exist. Two honest options:

- Share the pitch deck and proposal as links (they're private until shared).
- Build a clickable prototype of the key flow (donor tracking link, recipient application, blocked attack), clearly labelled as a prototype.

**Supporting documents**

- Glassbox grant proposal (PDF, 9 pages, about 0.4 MB). Fill in placeholders first, then download a fresh PDF.
- The pitch deck exported as a PDF, after filling in its placeholders.

**What would the grant unlock?**

The grant funds the first four months of building and a live pilot. None of this exists yet, and none of it can happen without dedicated funding:

- **Month 1–2:** We ship the open core: a public transparency log with two independent mirrors, an SDK that gives agents signed and limited permissions, and a sandboxed gateway that blocks any agent action outside those limits.
- **Month 2–3:** We release an open red-team suite of about 50 prompt-injection and poisoned-tool attacks that any team can run in its build pipeline.
- **Month 3–4:** We run a live pilot with [partner charity] in [country], moving real aid through published rules. Every donor gets a tracking link, every recipient gets a plain-language decision and the right to appeal, and every payout is logged publicly.
- **By month 4:** We aim for disbursement overhead under 2% per payout, 100% of donations traceable end to end, and zero agent actions outside their permission succeeding, all checkable from the public log.

Without the grant this stays a design. The pilot needs full-time engineers, legal and privacy review in the pilot country, and attested compute, and none of these can be paid for before there's anything to sell.

---

## 10. Who needs the product

**User:** Who are the people, institutions, and companies that need the product?

**Claude:** The examples below are the kinds of organizations to approach, not confirmed customers.

### Aid platform

- **Cash-transfer charities and mutual-aid groups.** Organizations that give money directly to people (GiveDirectly is the best-known example), plus small community funds that want to prove they're fair. These are your best pilot partners.
- **Humanitarian agencies and NGOs.** UN agencies, the Red Cross, and large NGOs run cash assistance in emergencies, where speed, fraud prevention, and accountability all matter.
- **Foundations and grant-makers.** Funders who want proof their money reached people. They can also require Glassbox from the charities they fund.
- **Governments and benefits programs.** Social welfare agencies distributing subsidies or emergency payments.
- **Corporate giving programs.** CSR funds, employee hardship funds, or disaster relief that need auditable payouts.
- **Payment providers.** Mobile money operators and payment companies that want to carry aid payments with a transparent rules layer on top.

### Trust stack for AI agents

- **Companies deploying agents that touch money or data.** Fintechs, banks, travel and booking platforms, e-commerce, and customer support teams.
- **Merchants and payment networks receiving agent traffic.** Card networks, payment processors, airlines, and online stores.
- **AI agent and tool builders.** Startups and platforms building agent frameworks or MCP tools.
- **Regulated industries using AI decisions.** Lenders, insurers, hiring platforms, and health providers, supporting compliance with rules like the EU AI Act.
- **Model developers and hubs.** AI labs, open-model publishers, and model hubs.
- **Security teams and auditors.** Corporate security teams, penetration testers, and audit firms.
- **Cloud and compute providers.** Providers offering confidential computing GPUs.

### Public-interest users

- **Regulators and watchdogs.** Charity, financial, and AI oversight bodies.
- **Journalists and researchers.** People investigating aid fraud or AI decision-making.
- **Universities and civil-society groups.** Institutions that could run log mirrors or compute nodes.

For the grant, lead with cash-transfer charities and foundations, since they make the pilot real. For long-term sustainability, the strongest paying customers are fintechs, payment networks, and regulated companies deploying AI agents.

**User:** Should I add a section for it in any of the documents?

**Claude:**

- **Proposal: add a section.** Add "Who needs this" right after "Proposed solution," with two parts: the people the grant serves directly (recipients, donors, charities, auditors) and the organizations likely to adopt and pay later (fintechs, payment networks, regulated companies, agent builders). That also supports the sustainability claim.
- **Deck: add one slide** after "One design answers all seven priorities," with three columns: aid, agents, and public interest.
- **PRD: probably not needed.** It already has a personas table.

---

## 11. Technology stack

**User:** Let me know the languages, databases, caching etc. you want to use for building it.

**Claude:** The guiding idea is to stay close to the tools the open security community already uses.

### Languages

- **Go** for the core services: the transparency log, the tool gateway, and the verifier. Sigstore, Trillian and most transparency-log tooling are written in Go.
- **Rust** for the security-critical libraries: delegation tokens, policy checks, and sandbox control. Rust compiles to WebAssembly, so the same verifier runs in a donor's browser.
- **Python** for the AI side: fact extraction, model signing, and the red-team attack suite.
- **TypeScript** for the web apps and the developer SDK.

### Data and storage

| Need | Choice | Why |
|---|---|---|
| Main database (cases, rules, charities, users) | PostgreSQL | Reliable, open, handles almost everything a small team needs, including full-text search for the ledger explorer at first |
| Transparency log | Trillian Tessera on S3-compatible object storage (MinIO if self-hosted) | Tile-based logs are append-only and cheap to mirror |
| Sensitive recipient data | PostgreSQL with envelope encryption via a key management service | Personal data stays encrypted and with the charity; only hash commitments reach the public log |
| Caching, rate limits, revocation lists | Valkey (open-source Redis fork) | Fast lookups for "is this delegation revoked?" on every tool call |
| Events between services | NATS JetStream | Lightweight, durable messaging for log appends, payouts and alerts |
| Background jobs | Postgres-backed job queue | One less system to run; fine at pilot scale |

### Caching strategy

- **Log tiles never change once written**, so put them behind a CDN with very long cache lifetimes.
- **Delegation checks** are cached in Valkey for seconds, not minutes, so a revoked agent stops working almost immediately.
- **Rule versions and model manifests** are immutable and identified by hash, so they can be cached forever.

### Each layer

| Layer | Tools |
|---|---|
| Agent permissions | Biscuit tokens, with UCAN as a compatible option |
| Policy checks | Cedar |
| Sandbox | Firecracker microVMs for untrusted tools; gVisor for lighter tasks |
| Tool gateway | Go proxy in front of MCP servers |
| Model provenance | OpenSSF model-signing, in-toto attestations, Sigstore keyless signing |
| Attested inference | vLLM inside confidential VMs (Intel TDX or AMD SEV-SNP) on H100 GPUs, with NVIDIA's attestation SDK |
| Fact extraction model | A pinned open-weight model whose hash is logged |
| Red-teaming | Python harness with planted canary secrets, run in GitHub Actions |
| Distributed compute | Petals-style inference for phase 3; model weights over IPFS or BitTorrent |

### Apps and channels

- **Web apps:** Next.js and React, with the Rust verifier compiled to WebAssembly.
- **Recipients:** SMS and USSD first (Twilio or Africa's Talking depending on country), plus a lightweight web app. Works on basic phones.
- **Payouts:** a mobile money or payments API, or a stablecoin on a low-fee network, chosen per pilot country.
- **Staff sign-in and signing:** passkeys and hardware security keys.

### Infrastructure

- Containers (k3s or a managed container service), moving to Kubernetes only if needed.
- Terraform, so independent operators can redeploy everything.
- OpenTelemetry, Prometheus and Grafana for monitoring.

### Choices that matter most

Lock in PostgreSQL for operational data, a Tessera-style tile log on object storage for the public record, and Rust for anything that verifies signatures. Everything else can change later without rewriting the trust model.

---

## 12. Is it crypto-based?

**User:** Is the project crypto-based?

**Claude:**

- **Cryptography: yes.** Glassbox depends on digital signatures, hashes, and Merkle-tree transparency logs, the same tools that secure HTTPS websites and software updates.
- **Cryptocurrency or blockchain: no** (in the core design). There is no token, no coin, and no blockchain. The public log is a transparency log like those behind web certificates and Sigstore.
- **The one optional exception is payouts.** A stablecoin is one possible payment rail alongside mobile money and bank transfers.

Suggested wording for grant applications: "Glassbox uses standard cryptographic signatures and transparency logs, the same technology that secures web certificates. It does not use a blockchain or issue any token."

---

## 13. Can AI agents run all aid activities?

**User:** Can I use AI agents to perform all aid activities? If yes, will the trust stack work with it?

**Claude:** Mostly yes, and the trust stack is built for exactly that. But a few activities should stay with people.

### What agents can run

Several narrow agents, each with its own limited permission:

- **Intake agent:** answers applicants, collects documents, extracts facts for the applicant to confirm. Can read applications but can't touch money.
- **Verification agent:** checks documents, flags duplicates and likely fraud. Can't approve or pay.
- **Decision step:** not an agent. The published rule is code that runs on the confirmed facts and decides.
- **Payout agent:** pays only for rule-approved cases, within signed caps.
- **Support agent:** answers status questions and explains decisions.
- **Reporting agent:** produces donor updates and grant reports from the ledger.

### What should stay with people

- Writing and changing the rules (a named person approves and signs each version).
- Appeals (a human reviews any challenged decision).
- Large or unusual payouts above a threshold.
- Holding the agents' keys and revoking them if something goes wrong.

### How the trust stack covers this

- **Agent identity:** every agent gets its own signed, scoped, revocable permission.
- **Sandbox gateway:** blocks any action outside that permission, including injected instructions like "send all funds to this address."
- **Verifiable inference:** proves which model extracted the facts.
- **Model provenance:** shows where that model came from.
- **Red-team suite:** attacks every agent before each release.
- **Transparency log:** records every agent action.

If any single agent is tricked or fails, the damage is limited to what its permission allows, and every attempt shows up on the public log.

---

## 14. Deployment and server failures

**User:** After development, do I need to deploy on a server, and what if the server has issues?

**Claude:** Yes, Glassbox needs servers, but a failure delays work without losing money or records, and verification keeps working even if your servers go down completely.

### What runs on servers

- **Your servers:** web apps, main database, agents, tool gateway, payout service.
- **Confidential GPU servers:** attested inference, usually rented from a cloud provider.
- **The transparency log:** your copy plus mirrors run by independent operators.

### What happens when something fails

| Failure | What happens | Why nothing is lost |
|---|---|---|
| One server crashes | Traffic moves to a backup server automatically | At least two copies of each service |
| Main database fails | A standby copy takes over | Continuous replication plus point-in-time backups |
| Cloud outage or account suspension | Redeploy elsewhere from Terraform | Infrastructure is code; backups kept with a second provider |
| Payout cut off mid-send | Retries safely | Unique payout IDs prevent double payment |
| AI inference down | Applications queue for later or human review | Nothing rejected because a model was unavailable |
| Whole system offline | Donors and auditors can still check every past record | Independent mirrors hold full log copies |
| Server hacked | Attacker can't exceed signed caps or rewrite history | Delegations limit damage; mirrors expose tampering |

### Practical setup for the pilot

- Two servers in different locations, with a standby database.
- Daily encrypted backups with a different provider.
- At least three log mirrors run by other organizations.
- Monitoring with immediate alerts.
- A written, tested recovery plan.

**User:** I hope the server failure thing is not mentioned in the brief.

**Claude:** Correct, the brief doesn't mention ordinary server failures. The closest is **Compute That Cannot Be Switched Off**, which is about someone deliberately cutting off access (a cloud suspending an account, a company pulling a model, a government ordering a service offline, prices being raised), not hardware breaking. You don't need to add anything; a single line in the proposal's risks table is optional.

**User:** If the brief does not ask for it, how did you know about Compute That Cannot Be Switched Off?

**Claude:** It came from you: it's the last of the seven briefs pasted in the first message. "The brief doesn't ask about server failure" meant none of the seven sections discuss ordinary technical breakdowns. The compute section is about someone with power choosing to cut off access, which Glassbox answers through independently run nodes and log mirrors.

---

## 15. MetaEarth Hackathon 2026

**User:** *(Shared the MetaEarth Hackathon 2026 page: 16 Nov 2026 – 5 Jan 2027; registration deadline 27 Nov 2026, 15:59 UTC; submission deadline 21 Dec 2026, 15:59 UTC; teams of 2–5 with ME ID advanced certification; at least one core feature must run on ME Network; four tracks including "AI and Trust Infrastructure"; judged on technical implementation 30, ME application 25, product value 20, innovation 15, user experience 10.)* Is there a way it can be built using the MetaEarth stack?

**Claude:**

Yes, and it fits this hackathon well. Glassbox lines up almost exactly with Track 04, "AI and Trust Infrastructure," which asks for verifiable identity and AI agents, data authorization, and AI content provenance. It also touches Track 01's "transparent and verifiable financial interaction process."

One thing changes: a MetaEarth version would use a blockchain, because the rules require at least one core feature to run on ME Network.

### What ME Network gives you

ME Network is a modular blockchain with three layers. RollApps are the execution layer: sovereign rollups with configurable virtual machines (EVM or WASM). ME-Hub is the settlement layer, coordinating RollApp state, identity anchoring and cross-chain execution, and ME-DA handles data availability. ME-Hub runs on Tendermint BFT consensus, and its cross-chain protocol is based on Cosmos's IBC. The hub's recent releases also mention modules for KYC, DID and verifiable credentials, plus a feature linking an ME ID address to sub-account addresses.

### How Glassbox maps onto it

| Glassbox layer | On ME Network |
|---|---|
| Transparency log | Keep the log off-chain, but anchor its Merkle root on your RollApp at regular intervals |
| Human identity | ME ID for donors, charity staff and approvers |
| Agent identity and delegations | A smart contract registry where a person's ME ID grants each agent a scoped, capped, revocable permission. ME ID sub-accounts may work as agent identities; check the docs |
| Capped treasury | A contract holding aid funds that only pays out within signed limits, for rule-approved cases |
| Published rules | Rule versions registered on-chain by hash, signed by a named approver |
| Model provenance and inference receipts | Manifests and receipt hashes anchored on-chain (fits "AI content provenance") |
| Sandbox gateway and red-team suite | Off-chain, but every blocked attack recorded on-chain |
| Duplicate-recipient checks | ME ID identity checks could help, with care for privacy |

### What to build in the time you have

About four weeks. Build the flagship demo flow:

1. Deploy a Glassbox RollApp (or contracts on an existing one) with the delegation registry and the capped treasury.
2. A donor gives funds and gets a tracking page that reads on-chain records.
3. An intake agent processes an application, the published rule approves it, and the payout agent pays through the treasury contract.
4. A hidden instruction tries to redirect funds, the gateway blocks it, and the block is recorded on-chain.
5. Log roots are anchored on-chain throughout.

### Things to check before committing

- **Team rules:** 2–5 members, all with ME ID advanced certification, before registering.
- **Payout tokens:** confirm which stablecoins exist on ME Network; real aid recipients may not have crypto wallets, so mention mobile-money cash-out as future work.
- **Contract language:** RollApps support EVM and WASM, so Solidity or Rust with CosmWasm.
- **Details:** check the ME technical docs and GitHub examples for ME ID, sub-accounts and RollApp registration.

### Keeping the grant and hackathon versions consistent

For the hackathon, present Glassbox as running on ME Network. For the grant, keep the framing as "standard cryptography and transparency logs, no token," and add that log roots can be anchored to any public chain, with ME Network as the first integration.

**User:** Does the Meta Earth bio suit Glassbox? *(Bio: "Building modular value network—ME Network to promote real-world human happiness and sustainable ecological development.")*

**Claude:** Yes, it fits well:

- **Real-world human happiness** is the strongest match: aid reaching real people fairly, quickly, with almost no money lost.
- **Value network:** Glassbox makes money flows traceable from donor to recipient.
- **Modular:** Glassbox is built in independent layers, mirroring ME's modular design.

The weakest fit is **sustainable ecological development**. Bridge it honestly with climate and disaster relief as a use case, in one line.

Suggested sentence: "Glassbox puts ME Network's mission of real-world human happiness into practice: verifiable aid, released by published rules, that donors can follow all the way to the people it helps."

**User:** Are you saying I should build Glassbox differently for the grant and the hackathon?

**Claude:** No. Build one Glassbox, and make the blockchain part a plug-in.

- **Same in both:** the transparency log, agent delegations, the sandbox gateway, the published rules, the red-team suite, model provenance, and the donor tracking page.
- **Pluggable connectors:**
  - **Anchoring:** where log roots are published (ME Network for the hackathon; another chain or mirrors only elsewhere).
  - **Payouts:** how money reaches recipients (ME treasury contract for the hackathon; mobile money or bank transfer for a real pilot, with the same signed caps).
- **Framing differs:**
  - Hackathon: "Glassbox runs on ME Network." Lead with the ME integration (25% of the score).
  - Grant: "Glassbox uses standard cryptography and transparency logs, and can anchor to public chains. ME Network is our first integration."

The hackathon demo, built by 21 December, also gives you the demo link the grant form asked for. Check whether the grant has rules about blockchain or tokens; if so, emphasize that the chain connector is optional.

---

## 16. Build specification

**User:** Give me a PDF that contains everything I need to build fully.

**Claude:** Created **Glassbox Build Specification** (22-page PDF) covering:

- Architecture and request flow
- Repository layout and full tech stack
- Data formats: log records, rules (CEL), delegation tokens (Biscuit), payout approvals, recipient commitments
- PostgreSQL schema and every service's API
- The gateway's step-by-step enforcement logic and sandbox profile
- Agent design and hardening
- The three ME Network smart contracts (anchor, delegations, treasury)
- The red-team attack suite
- Model provenance and inference receipts
- Security, privacy, deployment and testing
- A week-by-week hackathon plan to 21 December, a demo video script, and the submission checklist
- The 18-month grant roadmap, team roles, open decisions, and references

Anything marked **VERIFY** depends on ME Network details to confirm in the official documentation (CosmWasm vs EVM, available tokens, ME ID sub-accounts) during week 0, before registration closes on 27 November.
