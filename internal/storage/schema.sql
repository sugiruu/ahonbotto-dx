CREATE TABLE IF NOT EXISTS media (
 filename VARCHAR(64) PRIMARY KEY,
 time_marked_deletion INTEGER DEFAULT NULL,
 completed BOOLEAN DEFAULT FALSE
);
CREATE TABLE IF NOT EXISTS markov_chain (
 id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,
 guild VARCHAR(32) NOT NULL,
 channel VARCHAR(32) NOT NULL,
 enabled BOOLEAN DEFAULT FALSE
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_markov_chain_guild ON markov_chain(guild);
CREATE TABLE IF NOT EXISTS markov_chain_sentences (
 id VARCHAR(64) PRIMARY KEY,
 text TEXT NOT NULL,
 timestamp INTEGER NOT NULL,
 markov_chain_id INTEGER NOT NULL,
 FOREIGN KEY(markov_chain_id) REFERENCES markov_chain(id)
);
CREATE INDEX IF NOT EXISTS idx_markov_chain_id ON markov_chain_sentences(markov_chain_id);
CREATE INDEX IF NOT EXISTS idx_markov_chain_sentence_timestamp ON markov_chain_sentences(timestamp);
CREATE INDEX IF NOT EXISTS idx_markov_chain_sentences_newest ON markov_chain_sentences(markov_chain_id, timestamp DESC, length(id) DESC, id DESC);
