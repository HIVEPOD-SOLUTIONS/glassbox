/**
 * Whether every segment of a staff-proxy path (already URL-decoded by Next) can be joined into the
 * upstream path without changing it. A segment holding "/", a backslash, "%", "?", "#", NUL or another
 * control character could add a path level, start a query or fragment, or be decoded again upstream.
 */
export function staffPathSegmentsSafe(path: string[]): boolean {
  // eslint-disable-next-line no-control-regex
  return path.every((p) => !/[/\\%?#\u0000-\u001f\u007f]/.test(p));
}
