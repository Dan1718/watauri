import type { BackendUser } from "../backend";
import type { Contact } from "../context/contacts-provider";
import { isPhonePlaceholder, normalizeJid, resolveContactDisplayName } from ".";

type Identity = {
  id: string;
  name?: string;
  pushName?: string;
  displayName?: string;
  phoneNumber?: string;
  phone?: string;
  phoneJid?: string;
  lidJid?: string;
  isSaved?: boolean;
};

const usable = (name?: string) => name && name !== "Unknown contact" && !isPhonePlaceholder(name) ? name : undefined;

export function resolveMessageIdentity(
  identifier: string,
  participants: Identity[],
  getContact: (jid: string) => Contact | undefined,
  requireKnownIdentity = false,
) {
  const jids = identifier.includes("@")
    ? [normalizeJid(identifier)]
    : [`${identifier.replace(/^\+/, "")}@lid`, `${identifier.replace(/^\+/, "")}@s.whatsapp.net`];
  const participant = participants.find((candidate) =>
    [candidate.id, candidate.phoneJid, candidate.lidJid]
      .some((alias) => alias && jids.includes(normalizeJid(alias)))
  );
  const contacts = lookupContacts(participant, jids, getContact);
  if (requireKnownIdentity && !participant && !contacts.length) return undefined;
  if (!identifier.includes("@") && !participant && new Set(contacts.map((contact) => contact.phoneJid ?? contact.id)).size > 1) return undefined;
  const { contact, name: savedName, pushName } = selectNames(participant, contacts);
  const jid = identifier.includes("@") ? identifier : participant?.id ?? contact?.phoneJid ?? contact?.id;
  if (!jid) return undefined;
  const name = resolveContactDisplayName({
    name: savedName,
    pushName,
    phoneNumber: contact?.phone ?? participant?.phoneNumber ?? participant?.phone,
    jid: contact?.phoneJid ?? participant?.phoneJid ?? jid,
  });
  return { jid, name: name === "Unknown contact" ? undefined : name };
}

type Lookup = (jid: string) => Contact | undefined;

function lookupContacts(participant: Identity | undefined, jids: string[], getContact: Lookup) {
  const aliases = participant
    ? [participant.phoneNumber, participant.phone, participant.phoneJid, participant.lidJid, participant.id]
    : jids;
  const contacts = aliases
    .filter((alias): alias is string => Boolean(alias))
    .map(getContact)
    .filter((contact): contact is Contact => Boolean(contact));
  return contacts;
}

function selectNames(participant: Identity | undefined, contacts: Contact[]) {
  const saved = contacts.find((contact) => usable(contact.name));
  const named = contacts.find((contact) => usable(contact.pushName));
  const contact = saved ?? named ?? contacts[0];
  return {
    contact,
    name: saved?.name ?? (participant?.isSaved ? usable(participant.name) : undefined),
    pushName: named?.pushName ?? usable(participant?.pushName) ?? usable(participant?.displayName),
  };
}

export function resolveChatContact(id: string, participant: BackendUser | undefined, getContact: Lookup): Contact & { rank?: number } {
  const contacts = lookupContacts(participant, [id], getContact);
  const { contact, name, pushName } = selectNames(participant, contacts);
  const phone = participant?.phoneNumber || contact?.phone;
  const phoneJid = participant?.phoneJid || contact?.phoneJid;
  return {
    ...contact,
    id,
    name,
    pushName,
    displayName: resolveContactDisplayName({ name, pushName, phoneNumber: phone, jid: phoneJid || id }),
    contactAvatar: contact?.contactAvatar || participant?.avatar || "",
    statusMessage: contact?.statusMessage || participant?.status || "",
    phone,
    phoneJid,
    lidJid: participant?.lidJid || contact?.lidJid,
    isSaved: Boolean(name),
    rank: participant?.rank,
  };
}
