require("./register.cjs");

const assert = require("node:assert/strict");
const test = require("node:test");

const { loadFeedPage } = require("../src/app/browse/feedPage.ts");

const entry = { id: "entry-51", title: "Kinase", updated_at: "2026-11-10T00:00:00Z" };

/** Runs `run` with global.fetch answering from `answer`, and returns the URLs it was asked for. */
async function withFetch(answer, run) {
  const previousFetch = global.fetch;
  const requestedURLs = [];
  global.fetch = async (url) => {
    requestedURLs.push(String(url));
    return answer(requestedURLs.length);
  };
  try {
    await run();
  } finally {
    global.fetch = previousFetch;
  }
  return requestedURLs;
}

test("should load the page at the cursor as browse items, with the query trimmed", async () => {
  let page = null;
  const requestedURLs = await withFetch(
    () => ({ ok: true, status: 200, json: async () => ({ items: [entry], nextCursor: "cursor-after-51" }) }),
    async () => {
      page = await loadFeedPage("cursor-after-50", " kinase ", false);
    },
  );

  assert.deepEqual(requestedURLs, ["/browse/feed?limit=50&cursor=cursor-after-50&query=kinase"]);
  assert.equal(page.nextCursor, "cursor-after-51");
  assert.equal(page.items.length, 1);
  assert.equal(page.items[0].id, "entry-51");
  assert.equal(page.items[0].href, "/entries/entry-51");
});

test("should ask for obsolete entries on every page when the list includes them", async () => {
  // given
  const answer = () => ({ ok: true, status: 200, json: async () => ({ items: [entry], nextCursor: null }) });

  // when
  const requestedURLs = await withFetch(answer, async () => {
    await loadFeedPage("cursor-after-50", "kinase", true);
    await loadFeedPage("cursor-after-50", "", true);
  });

  // then
  assert.deepEqual(requestedURLs, [
    "/browse/feed?limit=50&cursor=cursor-after-50&query=kinase&include_obsolete=true",
    "/browse/feed?limit=50&cursor=cursor-after-50&include_obsolete=true",
  ]);
});

test("should keep the last page's null cursor, which alone ends the list", async () => {
  let page = null;
  await withFetch(
    () => ({ ok: true, status: 200, json: async () => ({ items: [entry], nextCursor: null }) }),
    async () => {
      page = await loadFeedPage("cursor-after-50", "", false);
    },
  );

  assert.notEqual(page, null);
  assert.equal(page.nextCursor, null);
});

test("should report a failure, not an empty last page, when the feed answers with an error", async () => {
  let page;
  await withFetch(
    () => ({ ok: false, status: 502, json: async () => ({ items: [], nextCursor: null }) }),
    async () => {
      page = await loadFeedPage("cursor-after-50", "", false);
    },
  );

  assert.equal(page, null);
});

test("should report a failure when the request does not reach the server", async () => {
  let page;
  await withFetch(
    () => {
      throw new TypeError("Failed to fetch");
    },
    async () => {
      page = await loadFeedPage("cursor-after-50", "", false);
    },
  );

  assert.equal(page, null);
});

test("should report a failure when the answer cannot be read", async () => {
  let page;
  await withFetch(
    () => ({
      ok: true,
      status: 200,
      json: async () => {
        throw new SyntaxError("Unexpected token < in JSON");
      },
    }),
    async () => {
      page = await loadFeedPage("cursor-after-50", "", false);
    },
  );

  assert.equal(page, null);
});

test("should ask for the same page again when a failed request is retried", async () => {
  let first;
  let second;
  const requestedURLs = await withFetch(
    (call) =>
      call === 1
        ? { ok: false, status: 504, json: async () => ({ items: [], nextCursor: null }) }
        : { ok: true, status: 200, json: async () => ({ items: [entry], nextCursor: null }) },
    async () => {
      first = await loadFeedPage("cursor-after-50", "kinase", false);
      second = await loadFeedPage("cursor-after-50", "kinase", false);
    },
  );

  assert.equal(first, null);
  assert.deepEqual(second.items.map((item) => item.id), ["entry-51"]);
  assert.equal(requestedURLs.length, 2);
  assert.equal(requestedURLs[0], requestedURLs[1]);
});
