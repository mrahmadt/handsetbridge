package io.github.mrahmadt.handsetbridge

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test

class PairingLinkTest {
    @Test
    fun parsesAnEncodedOriginAndCode() {
        val link = PairingLink.parse("handsetbridge://pair?origin=https%3A%2F%2Fgateway.example%3A8443&code=ab-CD_12")

        assertEquals("https://gateway.example:8443", link?.origin)
        assertEquals("ab-CD_12", link?.code)
    }

    @Test
    fun toleratesPastedWhitespaceAndQuotes() {
        val link = PairingLink.parse("  \"handsetbridge://pair?origin=https%3A%2F%2Fgateway.example&code=abc\"\n")

        assertEquals(PairingLink("https://gateway.example", "abc"), link)
    }

    @Test
    fun keepsAPlusInTheCodeLiteral() {
        assertEquals("a+b", PairingLink.parse("handsetbridge://pair?origin=https%3A%2F%2Fg.example&code=a+b")?.code)
    }

    @Test
    fun rejectsNonPairingQrCodesAndAmbiguousOrUnsafeDestinationsBeforePrefill() {
        val link = "handsetbridge://pair?origin=https%3A%2F%2Fg.example&code=abc"
        listOf(
            "otpauth://totp/Example?secret=EXAMPLE",
            link.replace("https", "http"),
            link.replace("g.example", "user%40g.example"),
            link.replace("g.example", "g.example%2Fmcp"),
            link.replace("pair?", "pair/other?"),
            "$link&origin=https%3A%2F%2Fother.example",
            "$link&code=other",
            "$link#fragment",
            "$link%0Axyz",
        ).forEach { assertNull(it, PairingLink.parse(it)) }
    }

    @Test
    fun rejectsOtherSchemesHostsAndMissingParts() {
        listOf(
            null,
            "",
            "https://gateway.example/pair?origin=x&code=y",
            "handsetbridge://other?origin=https%3A%2F%2Fg.example&code=abc",
            "handsetbridge://pair?origin=https%3A%2F%2Fg.example",
            "handsetbridge://pair?code=abc",
            "handsetbridge://pair",
            "handsetbridge://pair?origin=&code=abc",
            "not a uri at all",
            "handsetbridge://pair?origin=" + "a".repeat(3000) + "&code=abc",
        ).forEach { assertNull(it, PairingLink.parse(it)) }
    }

    @Test
    fun theCodeIsNeverPrinted() {
        assertFalse(PairingLink("https://g.example", "super-secret").toString().contains("super-secret"))
    }
}
