export const maxGuildBatch = 64;
export const maxGuildAccountInput = 4352;
export const maxGuildBanSeconds = 31536000;

export function guildAccountIDs(value) {
  const ids = [...new Set(String(value ?? '').trim().split(/[\s,，]+/).filter(Boolean))];
  if (!ids.length || ids.length > maxGuildBatch || ids.some((id) => !/^[A-Za-z0-9_.-]{1,64}$/.test(id))) {
    throw new Error('guild.invalidAccountList');
  }
  return ids;
}

export function guildReason(value) {
  const reason = String(value ?? '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
  if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) throw new Error('account.invalidReason');
  return reason;
}
