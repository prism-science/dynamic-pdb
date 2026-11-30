exports.redirect = function redirect(url) {
  const error = new Error(`NEXT_REDIRECT: ${url}`);
  error.digest = `NEXT_REDIRECT;replace;${url}`;
  throw error;
};

// Client components render on the server in unit tests; navigation is never followed there.
exports.useRouter = function useRouter() {
  return { push() {}, replace() {}, refresh() {}, back() {}, forward() {}, prefetch() {} };
};
