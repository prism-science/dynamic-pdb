require("./register.cjs");

const assert = require("node:assert/strict");
const test = require("node:test");

const {
  archiveStateTag,
  builtFromWithdrawnCoordinates,
  removalNotice,
} = require("../src/lib/archive-status.ts");

test("should say nothing when the PDB still serves the entry", () => {
  // when
  const notice = removalNotice(undefined);

  // then
  assert.equal(notice, null);
});

test("should link a successor to its registry entry when the registry has one", () => {
  // given
  const status = {
    state: "obsolete",
    obsoleted_at: "2024-01-17T00:00:00Z",
    superseded_by: [{ pdb_id: "8R76", entry_id: "dpdb_abcdefgh" }],
  };

  // when
  const notice = removalNotice(status);

  // then
  assert.deepEqual(notice, {
    sentence: "Obsoleted by the PDB",
    date: "Jan 17, 2024",
    successors: [{ pdbId: "8R76", href: "/entries/dpdb_abcdefgh", external: false }],
  });
});

test("should link a successor to RCSB when the registry has no entry for it", () => {
  // given
  const status = { state: "obsolete", superseded_by: [{ pdb_id: "8R78" }] };

  // when
  const notice = removalNotice(status);

  // then
  assert.deepEqual(notice, {
    sentence: "Obsoleted by the PDB",
    date: null,
    successors: [
      { pdbId: "8R78", href: "https://www.rcsb.org/structure/8R78", external: true },
    ],
  });
});

test("should keep the date in UTC when the obsolete date is at midnight", () => {
  // given
  const status = {
    state: "obsolete",
    obsoleted_at: "2018-03-07T00:00:00Z",
    superseded_by: [],
  };

  // when
  const notice = removalNotice(status);

  // then
  assert.equal(notice.date, "Mar 7, 2018");
  assert.deepEqual(notice.successors, []);
});

test("should give each removal state its own banner sentence and list tag", () => {
  // given
  const cases = [
    ["obsolete", "Obsoleted by the PDB", "Obsolete"],
    ["withdrawn", "Withdrawn by the PDB", "Withdrawn"],
    ["removed", "Removed from the PDB", "Removed"],
    ["transferred", "Transferred out of the PDB", "Transferred"],
  ];

  for (const [state, sentence, tag] of cases) {
    const status = { state, superseded_by: [] };

    // when
    const notice = removalNotice(status);

    // then
    assert.equal(notice.sentence, sentence, state);
    assert.equal(notice.date, null, state);
    assert.equal(archiveStateTag(status), tag, state);
  }
});

test("should log and show a state a later API version adds as its own text", (t) => {
  // given
  const status = { state: "superseded_in_part", superseded_by: [] };
  const consoleError = t.mock.method(console, "error", () => {});

  // when
  const notice = removalNotice(status);
  const tag = archiveStateTag(status);

  // then
  assert.equal(notice.sentence, "Marked superseded_in_part by the PDB");
  assert.equal(tag, "superseded_in_part");
  assert.deepEqual(
    consoleError.mock.calls.map((call) => call.arguments),
    [["unknown entry archive state: superseded_in_part"], ["unknown entry archive state: superseded_in_part"]],
  );
});

test("should tag nothing when the PDB still serves the entry", () => {
  // then
  assert.equal(archiveStateTag(undefined), null);
  assert.equal(archiveStateTag(null), null);
});

test("should label every typed model but the Deposited one when the PDB removed the entry", () => {
  // given
  const status = { state: "obsolete", superseded_by: [{ pdb_id: "9FXZ" }] };
  const models = [
    ["Multiconformer", status],
    ["Ensemble", status],
    [undefined, status],
    [null, status],
    ["Deposited", status],
    ["Multiconformer", undefined],
  ];

  // when
  const labelled = models.map(([modelType, entryStatus]) => builtFromWithdrawnCoordinates(modelType, entryStatus));

  // then
  assert.deepEqual(labelled, [true, true, false, false, false, false]);
});
