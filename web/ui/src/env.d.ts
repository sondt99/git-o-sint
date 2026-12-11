// The page imports its stylesheet for the bundler to pick up. This is the one
// thing page code needs from the build tool's types, declared here so that
// the page can be type checked with no ambient types at all: with them came
// Node's globals, and `process.env` then type checked in code that runs in a
// browser, where it does not exist.
declare module "*.css";
