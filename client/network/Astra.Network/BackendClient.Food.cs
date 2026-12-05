namespace Astra.Network;

public sealed record BackendCharacterBuff(string CharacterId, string Key, DateTimeOffset ExpiresAt, ulong Layer);
public sealed record BackendFoodReceipt(string Item, string Effect, int Health, BackendCharacterBuff? Buff = null);

public sealed partial class BackendClient
{
    public Task<BackendCharacterBuff[]> CharacterBuffsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendCharacterBuff[]>(HttpMethod.Get, "v1/player-save/character-buffs", null, stop);

    public Task<BackendFoodReceipt> UseFoodAsync(BackendGrant grant, string character, string item, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendFoodReceipt>(HttpMethod.Post,
        $"v1/rooms/{Uri.EscapeDataString(grant.Room.Id)}/food/use",
        new { seat_character_id = grant.CharacterId, character_id = character, item }, stop, requestId);
}
