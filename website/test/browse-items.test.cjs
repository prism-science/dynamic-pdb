require("./register.cjs");

const assert = require("node:assert/strict");
const test = require("node:test");

const {
  formatBrowseDate,
  methodShortLabel,
  parseBrowseView,
  toBrowseItem,
} = require("../src/lib/browse-items.ts");

test("should_draw_an_entry_from_the_fields_the_list_returns", () => {
  // given
  const entry = {
    id: "dpdb_llq1s674",
    title: "  Lysozyme at room temperature ",
    thumbnail_image_url: "https://files.example/thumb.png",
    external_refs: { pdb: "4N0X" },
    method: "X-ray crystallography",
    resolution: 1.2,
    space_group: "P 43 21 2",
    ligands: ["EDO", " CL ", ""],
    cofactors: null,
    updated_at: "2026-11-30T23:30:00Z",
  };

  // when
  const item = toBrowseItem(entry);

  // then
  assert.equal(item.name, "PDB 4N0X");
  assert.equal(item.title, "Lysozyme at room temperature");
  assert.equal(item.thumbnailURL, "https://files.example/thumb.png");
  assert.equal(item.resolution, 1.2);
  assert.equal(item.spaceGroup, "P 43 21 2");
  assert.deepEqual(item.ligands, ["EDO", "CL"]);
  assert.deepEqual(item.cofactors, []);
  assert.equal(item.href, "/entries/dpdb_llq1s674");
  assert.equal(item.matchLine, null);
  assert.deepEqual(item.externalRefs, { pdb: "4N0X" });
});

test("should_open_the_model_a_pdb_id_search_selected", () => {
  // given
  const entry = {
    id: "dpdb_7kr0abcd",
    updated_at: "2026-11-30T00:00:00Z",
    matched_models: [{ model_id: "dpdb_7kr0abcd_m_002", pdb_id: "8sc1" }],
  };

  // when
  const item = toBrowseItem(entry);

  // then
  assert.equal(item.href, "/entries/dpdb_7kr0abcd/models/dpdb_7kr0abcd_m_002");
  assert.equal(item.matchLine, "Opens model PDB 8SC1");
});

test("should_leave_missing_fields_empty_when_the_entry_has_none", () => {
  // given
  const entry = { id: "dpdb_00000000", updated_at: "2026-11-30T00:00:00Z", resolution: Number.NaN };

  // when
  const item = toBrowseItem(entry);

  // then
  assert.equal(item.title, null);
  assert.equal(item.thumbnailURL, null);
  assert.equal(item.method, null);
  assert.equal(item.resolution, null);
  assert.equal(item.spaceGroup, null);
  assert.deepEqual(item.ligands, []);
  assert.equal(item.externalRefs, null);
});

test("should_fall_back_to_cards_when_the_cookie_names_no_layout", () => {
  assert.equal(parseBrowseView("table"), "table");
  assert.equal(parseBrowseView("grid"), "grid");
  assert.equal(parseBrowseView("cards"), "cards");
  assert.equal(parseBrowseView("list"), "cards");
  assert.equal(parseBrowseView(undefined), "cards");
  assert.equal(parseBrowseView(null), "cards");
});

test("should_shorten_the_method_and_print_dates_in_utc", () => {
  assert.equal(methodShortLabel("X-ray crystallography"), "X-ray");
  assert.equal(methodShortLabel("ELECTRON MICROSCOPY"), "Cryo-EM");
  assert.equal(methodShortLabel("Solution NMR"), "NMR");
  assert.equal(methodShortLabel(null), "Unknown method");
  assert.equal(formatBrowseDate("2026-11-30T23:30:00Z"), "Nov 30, 2026");
  assert.equal(formatBrowseDate("not a date"), null);
  assert.equal(formatBrowseDate(null), null);
});

test("should_tag_an_entry_the_pdb_removed_when_the_list_includes_it", () => {
  // given
  const base = { id: "dpdb_g88ss939", external_refs: { pdb: "8CM8" }, updated_at: "2026-11-30T23:30:00Z" };
  const removed = { ...base, archive_status: { state: "withdrawn", superseded_by: [] } };

  // when
  const removedItem = toBrowseItem(removed);
  const currentItem = toBrowseItem(base);

  // then
  assert.equal(removedItem.archiveTag, "Withdrawn");
  assert.equal(currentItem.archiveTag, null);
});
