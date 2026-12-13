import sqlite3

import pytest

import contacts
from conftest import ALICE, BOB, FAMILY, LID_CHAT
from models import Contact


@pytest.mark.usefixtures("messages_db", "session_db")
class TestWithDatabases:
    def test_contact_name_by_phone_jid(self) -> None:
        assert contacts.contact_name("5511999990003@s.whatsapp.net") == "Carol Smith"

    def test_contact_name_falls_back_to_push_name(self) -> None:
        assert contacts.contact_name("5511999990004@s.whatsapp.net") == "Dave"

    def test_contact_name_resolves_lid(self) -> None:
        assert contacts.contact_name(LID_CHAT) == "Eve Shop"

    @pytest.mark.parametrize("jid", ["999@lid", "999@s.whatsapp.net", "120363@g.us"])
    def test_contact_name_unknown(self, jid: str) -> None:
        assert contacts.contact_name(jid) is None

    def test_sender_name_from_address_book_by_bare_lid(self) -> None:
        assert contacts.sender_name("123456789012345") == "Eve Shop"

    def test_sender_name_from_address_book_by_number(self) -> None:
        assert contacts.sender_name("5511999990003") == "Carol Smith"

    def test_sender_name_from_chats_table(self) -> None:
        assert contacts.sender_name("5511999990001") == "Alice"

    def test_sender_name_unknown_returns_input(self) -> None:
        assert contacts.sender_name("777") == "777"

    def test_search_contacts_by_name_skips_groups(self) -> None:
        assert contacts.search_contacts("ali") == [Contact(phone_number="5511999990001", name="Alice", jid=ALICE)]
        assert contacts.search_contacts("Family") == []

    def test_search_contacts_by_number(self) -> None:
        assert [c.jid for c in contacts.search_contacts("5511999990002")] == [BOB]

    def test_search_contacts_adds_address_book_with_lid(self) -> None:
        assert contacts.search_contacts("eve") == [Contact(phone_number="5511999990005", name="Eve Shop", jid=LID_CHAT)]

    def test_search_contacts_does_not_repeat_jids(self) -> None:
        jids = [c.jid for c in contacts.search_contacts("5511")]
        assert len(jids) == len(set(jids))
        assert LID_CHAT in jids and "5511999990003@s.whatsapp.net" in jids

    def test_search_address_book(self) -> None:
        assert contacts.search_address_book("Carol") == [
            Contact(phone_number="5511999990003", name="Carol Smith", jid="5511999990003@s.whatsapp.net")
        ]


def test_without_session_database_names_are_missing() -> None:
    assert contacts.contact_name(ALICE) is None
    assert contacts.search_address_book("a") == []
    assert contacts.expand_jids([ALICE]) == [ALICE]


@pytest.mark.usefixtures("messages_db")
def test_chat_name_replaces_the_number_only() -> None:
    assert contacts.chat_name(ALICE, "Alice") == "Alice"
    assert contacts.chat_name(ALICE, "5511999990001") == "5511999990001"
    assert contacts.chat_name(LID_CHAT, None) == LID_CHAT


@pytest.mark.usefixtures("broken_db")
def test_broken_messages_database_is_an_error() -> None:
    with pytest.raises(sqlite3.Error):
        contacts.search_contacts("a")
    assert contacts.search_address_book("a") == []


@pytest.mark.usefixtures("session_db")
def test_expand_phone_to_lid() -> None:
    assert contacts.expand_jids(["5511999990005@s.whatsapp.net"]) == ["5511999990005@s.whatsapp.net", LID_CHAT]


@pytest.mark.usefixtures("session_db")
def test_expand_lid_to_phone() -> None:
    assert contacts.expand_jids([LID_CHAT]) == [LID_CHAT, "5511999990005@s.whatsapp.net"]


@pytest.mark.usefixtures("session_db")
def test_expand_without_mapping() -> None:
    assert contacts.expand_jids([ALICE, FAMILY]) == [ALICE, FAMILY]
