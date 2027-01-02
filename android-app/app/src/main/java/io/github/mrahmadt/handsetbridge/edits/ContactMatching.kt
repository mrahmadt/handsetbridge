package io.github.mrahmadt.handsetbridge.edits

/**
 * Number and email matching exactly as the gateway does it, so a value the gateway names (from its
 * copy of the contact) finds the same row on the phone: an international number (leading `+` or
 * `00`) and a local one match when the local digits, at least 7, end the international digits.
 */
object ContactMatching {
    private const val MIN_SUFFIX_MATCH_DIGITS = 7
    private const val MIN_INTERNATIONAL_DIGITS = 5
    private const val MIN_LOCAL_DIGITS = 3

    private class NumberKey(val international: Boolean, val digits: String)

    fun sameNumber(a: String, b: String): Boolean {
        val keyA = parse(a)
        val keyB = parse(b)
        if (keyA != null && keyB != null) return numbersMatch(keyA, keyB)
        return a.trim() == b.trim()
    }

    fun sameEmail(a: String, b: String): Boolean = a.trim().equals(b.trim(), ignoreCase = true)

    /** Digits in [value], counting Arabic-Indic and Persian digits; the protocol wants at least 3 in a number. */
    fun digitCount(value: String): Int = value.count { digit(it) != null }

    private fun digit(char: Char): Char? = when (char) {
        in '0'..'9' -> char
        in '\u0660'..'\u0669' -> '0' + (char - '\u0660')
        in '\u06f0'..'\u06f9' -> '0' + (char - '\u06f0')
        else -> null
    }

    private fun parse(raw: String): NumberKey? {
        val digits = StringBuilder()
        var international = false
        val trimmed = raw.trim()
        for ((index, char) in trimmed.withIndex()) {
            val mapped = digit(char)
            when {
                mapped != null -> digits.append(mapped)
                char == '+' && index == 0 -> international = true
                char == ' ' || char == '-' || char == '.' || char == '(' || char == ')' || char == '\u00a0' -> Unit
                else -> return null
            }
        }
        var all = digits.toString()
        if (!international && all.startsWith("00")) {
            international = true
            all = all.substring(2)
        }
        if (international) {
            return if (all.length < MIN_INTERNATIONAL_DIGITS) null else NumberKey(true, all)
        }
        val local = all.trimStart('0')
        return if (local.length < MIN_LOCAL_DIGITS) null else NumberKey(false, local)
    }

    private fun numbersMatch(a: NumberKey, b: NumberKey): Boolean {
        if (a.international == b.international) return a.digits == b.digits
        val local = if (a.international) b else a
        val international = if (a.international) a else b
        return local.digits.length >= MIN_SUFFIX_MATCH_DIGITS && international.digits.endsWith(local.digits)
    }
}
