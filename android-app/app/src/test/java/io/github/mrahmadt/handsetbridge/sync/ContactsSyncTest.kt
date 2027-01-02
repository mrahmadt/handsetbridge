package io.github.mrahmadt.handsetbridge.sync

import android.provider.ContactsContract.CommonDataKinds.Email
import android.provider.ContactsContract.CommonDataKinds.Phone as PhoneKind
import io.github.mrahmadt.handsetbridge.net.Directive
import io.github.mrahmadt.handsetbridge.net.Tick
import io.github.mrahmadt.handsetbridge.protocol.ContactSnapshots
import io.github.mrahmadt.handsetbridge.protocol.SourceContact
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.sourceContact
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ContactsSyncTest {
    private fun people(vararg ids: Long): List<SourceContact> = ids.map { sourceContact(it) }

    private fun digestOf(contacts: List<SourceContact>) = ContactSnapshots.build(contacts).digest

    private fun Phone.types() = sink.frames.map { JSONObject(it).getString("type") }

    private fun Phone.snapshotIds() = contactFrames().map { it.getString("snapshot_id") }

    /** A phone whose first backfill already finished, so the next hello goes straight to steady state. */
    private suspend fun caughtUp(configure: Phone.() -> Unit = {}): Phone {
        val first = Phone().apply(configure)
        first.connect()
        return first.restart("process-2")
    }

    private fun Phone.share(contacts: List<SourceContact>) {
        policy.shareContacts = true
        contactsSource.contacts = contacts
    }

    @Test
    fun doesNothingWhileSharingIsOff() = suspendTest {
        val phone = caughtUp { contactsSource.contacts = people(1, 2) }

        phone.connect(contactsDigest = "")
        phone.session.onTick(Tick.CONTACTS_CHANGED)
        phone.session.onTick(Tick.KICK)

        assertTrue(phone.contactFrames().isEmpty())
        assertEquals("the address book is not even read while sharing is off", 0, phone.contactsSource.reads)
    }

    @Test
    fun sendsNothingToAGatewayThatDoesNotAdvertiseContacts() = suspendTest {
        val phone = caughtUp { share(people(1, 2)) }

        phone.connect(contactsDigest = null)
        listOf(Tick.CONTACTS_CHANGED, Tick.SETTINGS_CHANGED, Tick.KICK, Tick.RECONCILE, Tick.HOUSEKEEPING).forEach {
            assertEquals(Directive.Continue, phone.session.onTick(it))
        }

        assertTrue(phone.contactFrames().isEmpty())
        assertEquals(0, phone.contactsSource.reads)
        assertEquals(GatewayContacts.UNSUPPORTED, phone.contactsBoard.status.value.gateway)
        assertEquals("sms sync is unaffected", 1, phone.sink.ofType("sync.complete").size)
    }

    @Test
    fun doesNothingWithoutTheContactsPermission() = suspendTest {
        val phone = caughtUp {
            share(people(1, 2))
            contactsSource.readable = false
        }

        phone.connect(contactsDigest = "")
        phone.session.onTick(Tick.CONTACTS_CHANGED)

        assertTrue(phone.contactFrames().isEmpty())
        assertEquals(0, phone.contactsSource.reads)
    }

    @Test
    fun neverSendsBeforeHelloAck() = suspendTest {
        val phone = Phone().apply { share(people(1)) }

        phone.session.start()
        phone.session.onTick(Tick.CONTACTS_CHANGED)
        phone.session.onTick(Tick.SETTINGS_CHANGED)
        val early = phone.receive(Wire.contactsAck("snap1", "d", 1))

        assertEquals(listOf("hello"), phone.types())
        assertTrue("a contacts.ack before hello_ack is a protocol violation like any other frame", early is Directive.Close)
        assertEquals(0, phone.contactsSource.reads)
    }

    @Test
    fun sendsTheWholeSnapshotWhenTheDigestDiffers() = suspendTest {
        val contacts = people(1, 2)
        val phone = caughtUp { share(contacts) }

        phone.connect(contactsDigest = "")

        val frame = phone.contactFrames().single()
        assertEquals("snap1", frame.getString("snapshot_id"))
        assertEquals(0, frame.getInt("chunk"))
        assertTrue(frame.getBoolean("final"))
        assertEquals(digestOf(contacts), frame.getString("digest"))
        assertEquals(listOf("c1", "c2"), (0 until 2).map { frame.getJSONArray("contacts").getJSONObject(it).getString("contact_key") })
        assertTrue(phone.contactsBoard.status.value.syncing)
    }

    @Test
    fun sendsWhenTheGatewayHoldsADifferentDigest() = suspendTest {
        val phone = caughtUp { share(people(1, 2)) }

        phone.connect(contactsDigest = digestOf(people(1)))

        assertEquals(1, phone.contactFrames().size)
    }

    @Test
    fun theAckUpdatesTheGatewayDigestAndStopsFurtherSends() = suspendTest {
        val contacts = people(1, 2)
        val phone = caughtUp { share(contacts) }
        phone.connect(contactsDigest = "")

        phone.receive(Wire.contactsAck("snap1", digestOf(contacts), 2))
        phone.session.onTick(Tick.CONTACTS_CHANGED)
        phone.session.onTick(Tick.RECONCILE)

        assertEquals(1, phone.contactFrames().size)
        val status = phone.contactsBoard.status.value
        assertEquals(2, status.sharedCount)
        assertEquals(phone.clock.wall, status.sharedAtMs)
        assertFalse(status.syncing)
    }

    @Test
    fun skipsTheSnapshotWhenTheGatewayAlreadyHoldsTheSameDigest() = suspendTest {
        val contacts = people(1, 2, 3)
        val phone = caughtUp { share(contacts) }

        phone.connect(contactsDigest = digestOf(contacts))

        assertTrue(phone.contactFrames().isEmpty())
        assertEquals(3, phone.contactsBoard.status.value.sharedCount)
        assertEquals(GatewayContacts.SUPPORTED, phone.contactsBoard.status.value.gateway)
    }

    @Test
    fun clearsTheGatewaysCopyWhenSharingIsOff() = suspendTest {
        val phone = caughtUp { contactsSource.contacts = people(1, 2) }

        phone.connect(contactsDigest = "stale-digest")

        val frame = phone.contactFrames().single()
        assertTrue(frame.getBoolean("final"))
        assertEquals("", frame.getString("digest"))
        assertEquals(0, frame.getJSONArray("contacts").length())
        assertEquals("nothing is read to clear", 0, phone.contactsSource.reads)

        phone.receive(Wire.contactsAck("snap1", "", 0))
        phone.session.onTick(Tick.CONTACTS_CHANGED)
        assertEquals(1, phone.contactFrames().size)
        assertNull(phone.contactsBoard.status.value.sharedCount)
    }

    @Test
    fun turningSharingOffLaterClearsAndTurningItOnSendsAgain() = suspendTest {
        val contacts = people(1, 2)
        val phone = caughtUp { share(contacts) }
        phone.connect(contactsDigest = digestOf(contacts))
        assertTrue(phone.contactFrames().isEmpty())

        phone.policy.shareContacts = false
        phone.session.onTick(Tick.SETTINGS_CHANGED)
        val clear = phone.contactFrames().single()
        assertEquals(0, clear.getJSONArray("contacts").length())
        phone.receive(Wire.contactsAck("snap1", "", 0))

        phone.policy.shareContacts = true
        phone.session.onTick(Tick.SETTINGS_CHANGED)
        assertEquals(2, phone.contactFrames().size)
        assertEquals(digestOf(contacts), phone.contactFrames().last().getString("digest"))
    }

    @Test
    fun aRevokedPermissionStopsSharingAndClearsTheGatewayCopy() = suspendTest {
        val contacts = people(1)
        val phone = caughtUp { share(contacts) }
        phone.connect(contactsDigest = digestOf(contacts))

        phone.contactsSource.readable = false
        phone.session.onTick(Tick.KICK)

        val clear = phone.contactFrames().single()
        assertEquals(0, clear.getJSONArray("contacts").length())
        assertEquals("", clear.getString("digest"))
    }

    @Test
    fun resendsAfterAChangeAndKeepsOneSnapshotInFlight() = suspendTest {
        val phone = caughtUp { share(people(1, 2)) }
        phone.connect(contactsDigest = "")
        phone.receive(Wire.contactsAck("snap1", digestOf(people(1, 2)), 2))

        phone.contactsSource.contacts = people(1, 2, 3)
        phone.session.onTick(Tick.CONTACTS_CHANGED)
        assertEquals(listOf("snap1", "snap2"), phone.snapshotIds())

        phone.contactsSource.contacts = people(1, 2, 3, 4)
        phone.session.onTick(Tick.CONTACTS_CHANGED)
        phone.session.onTick(Tick.KICK)
        assertEquals("nothing more goes out until snap2 is acknowledged", listOf("snap1", "snap2"), phone.snapshotIds())

        phone.receive(Wire.contactsAck("snap2", digestOf(people(1, 2, 3)), 3))
        assertEquals(listOf("snap1", "snap2", "snap3"), phone.snapshotIds())
        assertEquals(digestOf(people(1, 2, 3, 4)), phone.contactFrames().last().getString("digest"))

        phone.receive(Wire.contactsAck("snap3", digestOf(people(1, 2, 3, 4)), 4))
        assertEquals(3, phone.contactFrames().size)
    }

    @Test
    fun anAckForAnotherSnapshotDoesNotReleaseTheOneInFlight() = suspendTest {
        val phone = caughtUp { share(people(1)) }
        phone.connect(contactsDigest = "")

        phone.receive(Wire.contactsAck("someone-else", "x", 1))
        phone.contactsSource.contacts = people(1, 2)
        phone.session.onTick(Tick.CONTACTS_CHANGED)

        assertEquals(listOf("snap1"), phone.snapshotIds())
        assertTrue(phone.contactsBoard.status.value.syncing)
    }

    @Test
    fun aConnectionLostMidSnapshotIsRecoveredByTheNextHelloAck() = suspendTest {
        val contacts = people(1, 2)
        val first = caughtUp { share(contacts) }
        first.connect(contactsDigest = "")
        assertEquals(1, first.contactFrames().size)

        val second = first.restart("process-3")
        second.connect(contactsDigest = "")

        assertEquals(1, second.contactFrames().size)
        assertEquals(digestOf(contacts), second.contactFrames().single().getString("digest"))
    }

    @Test
    fun contactsWaitForTheSmsStreamAndNeverDelayIt() = suspendTest {
        val first = Phone().also { it.source.add(1, it.clock.wall - 1000) }
        first.connect()
        first.receive(Wire.ack(1))
        val phone = first.restart("process-2").apply {
            share(people(1))
            source.add(2, clock.wall - 10)
        }

        phone.connect(ack = 1, contactsDigest = "")
        assertEquals(listOf(2L), phone.upserts().map { it.getLong("seq") })
        assertTrue(phone.contactFrames().isEmpty())
        assertTrue(phone.sink.ofType("sync.complete").isEmpty())

        phone.receive(Wire.ack(2))

        val types = phone.types()
        assertEquals(1, phone.sink.ofType("sync.complete").size)
        assertEquals(1, phone.contactFrames().size)
        assertTrue("sync.complete goes out before the contacts", types.indexOf("sync.complete") < types.indexOf("contacts.snapshot"))
        assertTrue(phone.status.status.value.syncComplete)
    }

    @Test
    fun aFailingProviderKeepsTheConnectionAndIsRetriedOnTheNextReconcile() = suspendTest {
        val phone = caughtUp {
            share(people(1))
            contactsSource.failWith = IllegalStateException("provider gone")
        }

        assertEquals(Directive.Continue, phone.connect(contactsDigest = ""))
        assertTrue(phone.contactFrames().isEmpty())
        assertTrue(phone.contactsBoard.status.value.readFailed)

        phone.session.onTick(Tick.HOUSEKEEPING)
        assertEquals("no tight retry loop", 1, phone.contactsSource.reads)

        phone.contactsSource.failWith = null
        assertEquals(Directive.Continue, phone.session.onTick(Tick.RECONCILE))
        assertEquals(1, phone.contactFrames().size)
        assertFalse(phone.contactsBoard.status.value.readFailed)
    }

    @Test
    fun aSocketThatRefusesFramesLeavesNothingInFlight() = suspendTest {
        val phone = caughtUp { share(people(1)) }
        phone.connect(contactsDigest = "")
        phone.receive(Wire.contactsAck("snap1", digestOf(people(1)), 1))
        phone.contactsSource.contacts = people(1, 2)
        phone.sink.open = false

        phone.session.onTick(Tick.CONTACTS_CHANGED)
        phone.sink.open = true
        phone.session.onTick(Tick.CONTACTS_CHANGED)

        assertEquals("the abandoned snapshot does not block the next one", listOf("snap1", "snap3"), phone.snapshotIds())
    }

    @Test
    fun theProviderLabelsMapToTheWireLabels() {
        assertEquals("mobile", ContactLabels.phone(PhoneKind.TYPE_MOBILE, null))
        assertEquals("mobile", ContactLabels.phone(PhoneKind.TYPE_WORK_MOBILE, null))
        assertEquals("home", ContactLabels.phone(PhoneKind.TYPE_HOME, null))
        assertEquals("work", ContactLabels.phone(PhoneKind.TYPE_WORK, null))
        assertEquals("other", ContactLabels.phone(PhoneKind.TYPE_FAX_WORK, null))
        assertEquals("other", ContactLabels.phone(PhoneKind.TYPE_PAGER, null))
        assertEquals("Gym", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "Gym"))
        assertEquals("other", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "  "))
        assertEquals("work", ContactLabels.email(Email.TYPE_WORK, null))
        assertEquals("other", ContactLabels.email(Email.TYPE_OTHER, null))
        assertEquals("School", ContactLabels.email(Email.TYPE_CUSTOM, "School"))
    }

    @Test
    fun appleImportedLabelsAreUnwrapped() {
        // Contacts synced from iCloud or imported from Apple vCards keep Apple's internal label markers.
        assertEquals("mobile", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<Mobile>!\$_"))
        assertEquals("home", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<Home>!\$_"))
        assertEquals("work", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<Work>!\$_"))
        assertEquals("other", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<Other>!\$_"))
        assertEquals("other fax", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<OtherFAX>!\$_"))
        assertEquals("main", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<Main>!\$_"))
        assertEquals("home page", ContactLabels.email(Email.TYPE_CUSTOM, "_\$!<HomePage>!\$_"))
        assertEquals("icloud", ContactLabels.email(Email.TYPE_CUSTOM, "_\$!<iCloud>!\$_"))
        assertEquals("other", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "_\$!<>!\$_"))
        assertEquals("iPhone", ContactLabels.phone(PhoneKind.TYPE_CUSTOM, "iPhone"))
    }
}
