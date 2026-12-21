/**
 * The digest the built-in message reader names in its receipts (agents/glassbox_agents/model.py, HeuristicExtractor: sha256 of the label
 * "glassbox-heuristic-extractor-v1"). It has no model weights, so no manifest can exist for it: the Models page says what it is instead of calling
 * it an unknown model. The test recomputes it, so it cannot drift from the Python side.
 */
export const BUILTIN_READER_LABEL = "glassbox-heuristic-extractor-v1";
export const BUILTIN_READER_DIGEST = "sha256:888dfd46ae973512a2098a83f096f516a29e2112169a76df7c9fa7e0f36737e0";
