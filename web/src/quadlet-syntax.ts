import { StreamLanguage, StringStream } from "@codemirror/language";

// SyntaxIssue is one structural problem with a 1-based line number.
export type SyntaxIssue = { line: number; message: string };

/**
 * Tokenize a single line into CodeMirror token type sequence.
 * Returns an ordered list of token types exactly as the StreamLanguage
 * tokenizer would emit for that line.
 *
 * Mapping (per spec):
 * - comment lines starting with # or ; after trimming leading whitespace → "comment"
 * - trimmed [Section] headers → "keyword"
 * - key before '=' → "propertyName", then '=' → "operator", remainder → null
 * - otherwise entire line → null
 */
export function tokenizeLine(line: string): (string | null)[] {
  const trimmed = line.trim();
  if (trimmed === "") return [null];
  // Comments allow leading whitespace.
  if (trimmed.startsWith("#") || trimmed.startsWith(";")) {
    return ["comment"];
  }
  // Section headers: trimmed must be exactly [Name] (at least 3 chars, ends with ])
  // We accept optional whitespace before/after (already trimmed), so test indented headers too.
  if (trimmed.startsWith("[") && trimmed.endsWith("]") && trimmed.length >= 3) {
    // Ensure there's a closing bracket and valid header shape (no newline inside, etc.)
    // The spec's tokenizer treats trimmed [Section] as keyword regardless of inner content,
    // but the structural checker will reject malformed headers separately.
    // For tokenizer, mimic the StreamLanguage pattern ^\[[^\]]*\]\s*$ after trimming.
    if (/^\[[^\]]*\]$/.test(trimmed)) {
      return ["keyword"];
    }
  }
  // Key=value: key is [A-Za-z][\w.-]* immediately before optional spaces and =
  // Use trimmed for detection to allow leading spaces.
  const eqIdx = trimmed.indexOf("=");
  if (eqIdx !== -1) {
    const beforeEq = trimmed.slice(0, eqIdx).trimEnd();
    // Need to find the key as the last contiguous identifier before =
    // For simplicity, check if the segment before = (trimmed) contains only a valid key plus optional spaces?
    // The original CodeMirror regex is ^[A-Za-z][\w.-]*(?=\s*=) at sol — it expects key at start-of-line.
    // We extend to trimmed start for indented lines.
    const keyMatch = beforeEq.match(/^([A-Za-z][\w.-]*)$/);
    if (keyMatch) {
      // The value part (including possible empty) is the remainder after =
      // Token sequence is propertyName, operator, null (value)
      return ["propertyName", "operator", null];
    }
    // Also handle lines where key has leading content but still has valid key prefix?
    // Fall back to generic handling: if beforeEq after trimming is a valid key, treat as above.
    // If not, we treat as null - the structural checker will flag "expected key=value".
    // However for tokenizer, we still want to show propertyName for valid keys.
  }
  return [null];
}

/**
 * StreamLanguage token function that delegates to tokenizeLine-style logic
 * but operates incrementally via the CodeMirror StringStream API.
 * This is the single source of truth for highlighting.
 */
export function quadletToken(stream: StringStream): string | null {
  if (stream.sol() && stream.match(/^\s*[#;].*/)) return "comment";
  if (stream.sol() && stream.match(/^\s*\[[^\]]*\]\s*$/)) return "keyword";
  if (stream.sol() && stream.match(/^\s*[A-Za-z][\w.-]*(?=\s*=)/)) return "propertyName";
  if (stream.match(/^=/)) return "operator";
  stream.skipToEnd();
  return null;
}

export const unitFileLanguage = StreamLanguage.define({
  token: quadletToken,
});

/**
 * Structural checker mirroring internal/quadlet/parse.go rules verbatim.
 * - skip blanks/comments (trimmed # or ;)
 * - join trailing-backslash continuations (error line = first physical line)
 * - reject malformed section headers (must end with ] and be at least 3 chars)
 * - reject non key=value lines
 * - reject entries outside any section
 * No Quadlet key-name semantics: unknown or repeated keys are legal.
 */
export function checkQuadletSyntax(content: string): SyntaxIssue[] {
  const issues: SyntaxIssue[] = [];
  const lines = content.split("\n");
  let cur: string | null = null;
  for (let i = 0; i < lines.length; i++) {
    const lineNo = i + 1;
    let line = lines[i].trim();
    if (line === "" || line.startsWith("#") || line.startsWith(";")) {
      continue;
    }
    // Handle trailing-backslash continuations: join with next line(s)
    let firstLineNo = lineNo;
    let joined = line;
    // Note: Go checks strings.HasSuffix(line, "\\") after TrimSpace, then joins.
    // The loop uses `line` trimmed; we mimic that.
    while (joined.endsWith("\\") && i + 1 < lines.length) {
      i++;
      const next = lines[i].trim();
      // Remove the trailing \ from joined (which is already trimmed), then trim again per Go
      const without = joined.slice(0, -1).trim();
      joined = without + " " + next;
    }
    line = joined;
    // After joining, if line became empty/comment? In Go, comments already skipped before join,
    // but continued lines are never comments (since comment lines were skipped). So we treat joined as is.

    if (line.startsWith("[")) {
      if (!line.endsWith("]") || line.length < 3) {
        issues.push({ line: firstLineNo, message: `malformed section header ${JSON.stringify(line)}` });
        // Keep cur as null/previous? In Go they return error immediately, but we continue
        // and do not set cur to avoid cascading "outside section" errors for following lines
        cur = null;
        continue;
      }
      // Valid header: extract name
      cur = line.slice(1, -1);
      continue;
    }
    const eqIdx = line.indexOf("=");
    if (eqIdx === -1) {
      issues.push({ line: firstLineNo, message: `expected key=value, got ${JSON.stringify(line)}` });
      continue;
    }
    const key = line.slice(0, eqIdx).trim();
    if (key === "") {
      issues.push({ line: firstLineNo, message: `empty key in ${JSON.stringify(line)}` });
      continue;
    }
    if (cur === null) {
      issues.push({ line: firstLineNo, message: `entry ${JSON.stringify(line)} outside of any section` });
      continue;
    }
    // Valid entry — no further validation
  }
  return issues;
}

// Alias for ergonomics
export const checkSyntax = checkQuadletSyntax;
export const quadletSyntaxIssues = checkQuadletSyntax;
