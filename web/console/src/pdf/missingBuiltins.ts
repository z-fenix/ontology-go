// What PDF.js uses and Chromium 111 lacks, besides what the legacy build of PDF.js brings along itself. Both the page
// and the worker need this before PDF.js.
import "core-js/actual/array-buffer/transfer-to-fixed-length"; // Chromium 114, for embedded fonts
import "core-js/actual/promise/with-resolvers"; // Chromium 119
