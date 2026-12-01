using System.Net;
using System.Text.Json;
using Astra.Network;

internal static class AccountDataChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(32));
        var stop = timeout.Token;
        using var account = new BackendClient(entry);
        using var secondLogin = new BackendClient(worker);
        using var peer = new BackendClient(worker);
        var username = Guid.NewGuid().ToString("N");
        var email = $"{username}@example.test";
        var peerUsername = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await account.RegisterAsync(username, "Account export owner", password, email, stop);
        await peer.RegisterAsync(peerUsername, "Account export peer", password, stop: stop);
        await account.LoginAsync(username, password, stop);
        await secondLogin.LoginAsync(username, password, stop);
        await peer.LoginAsync(peerUsername, password, stop);
        var ownerId = account.Session!.Id;
        var peerId = peer.Session!.Id;

        await CheckSaveSlotsAsync(account, secondLogin, peer, stop);

        var template = (await account.TemplatesAsync(stop)).First(template => !template.RequiresAcquisition);
        var character = await account.CreateCharacterAsync("Export owner", template.Key, stop);
        var peerCharacter = await peer.CreateCharacterAsync("Export peer", template.Key, stop);
        var owned = await account.WriteStorageAsync("preferences", "account-export", JsonSerializer.SerializeToElement(new { stage = 8 }), stop: stop);
        var innocent = await peer.WriteStorageAsync("preferences", "account-export", JsonSerializer.SerializeToElement(new { stage = 72 }), stop: stop);
        var message = $"Own export record {Guid.NewGuid():N}";
        var peerMessage = $"Peer export record {Guid.NewGuid():N}";
        await account.SendChatAsync("world", "global", message, Guid.NewGuid().ToString("N"), stop: stop);
        await peer.SendChatAsync("world", "global", peerMessage, Guid.NewGuid().ToString("N"), stop: stop);

        await ExpectStatusAsync(secondLogin.ExportAccountDataAsync(Guid.NewGuid().ToString("N"), stop), HttpStatusCode.Forbidden,
            "account_proof_rejected");
        var export = await secondLogin.ExportAccountDataAsync(password, stop);
        var profile = export.GetProperty("account");
        var data = export.GetProperty("characters").EnumerateArray().Single();
        var saved = export.GetProperty("storage_objects").EnumerateArray().Single();
        var fullDocument = export.GetRawText();
        if (export.GetProperty("format_version").GetInt32() != 1 || !export.GetProperty("exported_at").TryGetDateTimeOffset(out _) ||
            profile.GetProperty("id").GetString() != ownerId || profile.GetProperty("email").GetString() != email ||
            data.GetProperty("id").GetString() != character.Id || data.GetProperty("save").GetProperty("format_version").GetInt32() != 1 ||
            saved.GetProperty("revision").GetString() != owned.Revision || saved.GetProperty("value").GetProperty("stage").GetInt32() != 8 ||
            !fullDocument.Contains(message, StringComparison.Ordinal) || fullDocument.Contains(peerMessage, StringComparison.Ordinal) ||
            fullDocument.Contains(peerCharacter.Id, StringComparison.Ordinal) || fullDocument.Contains(account.Session.AccessToken, StringComparison.Ordinal))
            throw new InvalidOperationException("The authorized export lost ownership data or exposed unrelated or credential data.");

        var deletionKey = BackendClient.CreateAccountDeletionKey();
        await ExpectStatusAsync(account.DeleteAccountAsync(peerId, password, deletionKey, stop), HttpStatusCode.BadRequest);
        await ExpectStatusAsync(account.DeleteAccountAsync(ownerId, Guid.NewGuid().ToString("N"), deletionKey, stop),
            HttpStatusCode.Forbidden, "account_proof_rejected");
        if ((await account.AccountAsync(stop)).Id != ownerId)
            throw new InvalidOperationException("A rejected deletion proof interrupted the authorized account.");
        var pending = await account.DeleteAccountAsync(ownerId, password, deletionKey, stop);
        if (account.Session is not null)
            throw new InvalidOperationException("The deleting client retained its session.");
        await ExpectStatusAsync(secondLogin.ExportAccountDataAsync(password, stop), HttpStatusCode.Unauthorized);
        await ExpectStatusAsync(secondLogin.LoginAsync(username, password, stop), HttpStatusCode.Unauthorized);
        await ExpectStatusAsync(secondLogin.AccountDeletionAsync(BackendClient.CreateAccountDeletionKey(), stop), HttpStatusCode.NotFound);
        await WaitForDeletionAsync(secondLogin, deletionKey, pending, stop);
        var peerExport = await peer.ExportAccountDataAsync(password, stop);
        if (peerExport.GetProperty("account").GetProperty("id").GetString() != peerId ||
            peerExport.GetProperty("storage_objects").EnumerateArray().Single().GetProperty("revision").GetString() != innocent.Revision)
            throw new InvalidOperationException("Deleting the current account changed an unrelated player's account or save.");

        await CheckGuestDeletionAsync(entry, worker, peer, peerCharacter, stop);
        Console.WriteLine("C# account export, proof, receipts, guest room eviction and surviving GNS peer verified across hosts.");
    }

    private static async Task CheckSaveSlotsAsync(BackendClient account, BackendClient secondLogin, BackendClient peer,
        CancellationToken stop)
    {
        const int slot = 12;
        if ((await account.ListSaveSlotsAsync(stop)).Length != 0)
            throw new InvalidOperationException("A new account had existing save slots.");

        var emptySave = await account.WriteSaveSlotAsync(slot, JsonSerializer.SerializeToElement<object?>(null), stop: stop);
        var loaded = await secondLogin.ReadSaveSlotAsync(slot, stop);
        var metadata = (await secondLogin.ListSaveSlotsAsync(stop)).Single();
        if (emptySave.Value.ValueKind != JsonValueKind.Null || loaded.Value.ValueKind != JsonValueKind.Null ||
            loaded.Slot != slot || loaded.Revision != emptySave.Revision || loaded.UpdatedAt != emptySave.UpdatedAt ||
            metadata != new BackendSaveSlotMetadata(slot, emptySave.Revision, emptySave.UpdatedAt) || metadata.UpdatedAt == default)
            throw new InvalidOperationException("A JSON null save or its metadata changed across hosts.");
        await ExpectStatusAsync(peer.ReadSaveSlotAsync(slot, stop), HttpStatusCode.NotFound, "not_found");

        var value = JsonSerializer.SerializeToElement(new[] { ulong.MaxValue });
        await ExpectStatusAsync(secondLogin.WriteSaveSlotAsync(slot, value, stop: stop), HttpStatusCode.Conflict, "conflict");
        var updated = await secondLogin.WriteSaveSlotAsync(slot, value, emptySave.Revision, stop);
        if (updated.Revision == emptySave.Revision || (await account.ReadSaveSlotAsync(slot, stop)).Value[0].GetUInt64() != ulong.MaxValue)
            throw new InvalidOperationException("An array or its exact numeric value changed across hosts.");
        await ExpectStatusAsync(account.DeleteSaveSlotAsync(slot, emptySave.Revision, stop), HttpStatusCode.Conflict, "conflict");

        const int maxStringLength = 16 * 1024 - 2;
        var stringValue = new string('<', maxStringLength);
        using var boundary = JsonDocument.Parse($"\"{stringValue}\"");
        await account.WriteSaveSlotAsync(slot, boundary.RootElement, updated.Revision, stop);
        var fullSave = await secondLogin.ReadSaveSlotAsync(slot, stop);
        updated = await secondLogin.WriteSaveSlotAsync(slot, fullSave.Value, fullSave.Revision, stop);
        if (updated.Value.GetString() != stringValue)
            throw new InvalidOperationException("Reading and writing an exact 16 KiB save changed its contents.");

        var nestedValue = new string('[', 60) + "0" + new string(']', 60);
        using var nested = JsonDocument.Parse(nestedValue);
        using var tooDeep = JsonDocument.Parse($"[{nestedValue}]");
        updated = await account.WriteSaveSlotAsync(slot, nested.RootElement, updated.Revision, stop);
        await ExpectStatusAsync(account.WriteSaveSlotAsync(slot, tooDeep.RootElement, updated.Revision, stop),
            HttpStatusCode.BadRequest, "invalid");
        var nestedSave = await secondLogin.ReadSaveSlotAsync(slot, stop);
        if (nestedSave.Revision != updated.Revision || nestedSave.Value.GetRawText() != nestedValue)
            throw new InvalidOperationException("A save at the nesting limit changed after rejecting a deeper value.");

        await account.DeleteSaveSlotAsync(slot, updated.Revision, stop);
        if ((await secondLogin.ListSaveSlotsAsync(stop)).Length != 0)
            throw new InvalidOperationException("The deleted slot remained in the remote account directory.");

        Console.WriteLine("C# save slot CRUD, 16 KiB JSON round trip, nesting limit and owner isolation verified across hosts.");
    }

    private static async Task CheckGuestDeletionAsync(string entry, string worker, BackendClient peer, BackendCharacter peerCharacter,
        CancellationToken stop)
    {
        using var guest = new BackendClient(entry);
        using var resumed = new BackendClient(worker);
        var key = BackendClient.CreateGuestKey();
        await guest.LoginGuestAsync(key, "Temporary export player", stop);
        await resumed.LoginGuestAsync(key, stop: stop);
        await ExpectStatusAsync(resumed.ExportGuestAccountDataAsync(BackendClient.CreateGuestKey(), stop), HttpStatusCode.Forbidden,
            "account_proof_rejected");
        if (!(await resumed.ExportGuestAccountDataAsync(key, stop)).GetProperty("account").GetProperty("guest").GetBoolean())
            throw new InvalidOperationException("Guest export lost the account's status.");

        var guestCharacter = await guest.CreateCharacterAsync("Guest before deletion", peerCharacter.Template, stop);
        var guestRoom = await guest.CreateRoomAsync("Guest-owned room", "arena", false, stop);
        var survivingRoom = await peer.CreateRoomAsync("Peer-owned room", "arena", false, stop);
        if ((await peer.RoomAsync(guestRoom.Id, stop)).Id != guestRoom.Id)
            throw new InvalidOperationException("The guest did not own an active room before deletion.");
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var victim = Dial(await guest.ReserveAsync(survivingRoom.Id, guestCharacter.Id, stop));
        using var survivor = Dial(await peer.ReserveAsync(survivingRoom.Id, peerCharacter.Id, stop));
        while (victim.State != ClientState.Active || survivor.State != ClientState.Active || !Sees(survivor, victim.ActorId))
        {
            victim.Update();
            survivor.Update();
            if (victim.State == ClientState.Failed || survivor.State == ClientState.Failed)
                throw new InvalidOperationException($"Deletion fixture could not join the shared room. {victim.Error} {survivor.Error}");
            await Task.Delay(6, stop);
        }
        var guestActor = victim.ActorId;
        var priorTick = survivor.LatestTick;
        var deletionKey = BackendClient.CreateAccountDeletionKey();
        var pending = await resumed.DeleteGuestAccountAsync(resumed.Session!.Id, key, deletionKey, stop);
        if (resumed.Session is not null)
            throw new InvalidOperationException("The guest client retained its session after deleting the account.");
        await ExpectStatusAsync(guest.AccountAsync(stop), HttpStatusCode.Unauthorized);
        await ExpectStatusAsync(guest.LoginGuestAsync(key, stop: stop), HttpStatusCode.Unauthorized);
        var receipt = WaitForDeletionAsync(guest, deletionKey, pending, stop);
        while (!receipt.IsCompletedSuccessfully || victim.State is not (ClientState.Disconnected or ClientState.Failed) ||
            survivor.LatestTick <= priorTick || Sees(survivor, guestActor))
        {
            if (receipt.IsCompleted)
                await receipt;
            victim.Update();
            survivor.Update();
            if (survivor.State != ClientState.Active)
                throw new InvalidOperationException("The unrelated player's active room connection was closed during deletion.");
            await Task.Delay(6, stop);
        }
        await ExpectStatusAsync(peer.RoomAsync(guestRoom.Id, stop), HttpStatusCode.NotFound);
        while ((await peer.RoomAsync(survivingRoom.Id, stop)).Connected != 1)
        {
            survivor.Update();
            if (survivor.State != ClientState.Active)
                throw new InvalidOperationException("The peer left its room while its directory count refreshed.");
            await Task.Delay(100, stop);
        }
        if ((await peer.CharactersAsync(stop)).Single().Id != peerCharacter.Id)
            throw new InvalidOperationException("The unrelated character changed during account deletion.");
        await peer.CloseRoomAsync(survivingRoom.Id, stop);
    }

    private static GameClient Dial(BackendGrant grant)
    {
        var client = new GameClient(new ClientOptions { AllowDirectIp = true });
        try { client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes()); }
        catch { client.Dispose(); throw; }
        return client;
    }

    private static bool Sees(GameClient client, uint actor)
    {
        foreach (var visible in client.LatestActors)
            if (visible.Id == actor)
                return true;
        return false;
    }

    private static async Task WaitForDeletionAsync(BackendClient remote, string key, BackendAccountDeletion pending, CancellationToken stop)
    {
        if (pending is not { State: "pending", CompletedAt: null } || pending.RequestedAt == default)
            throw new InvalidOperationException("The accepted deletion did not return a pending receipt.");
        while (true)
        {
            var status = await remote.AccountDeletionAsync(key, stop);
            if (status.RequestedAt != pending.RequestedAt)
                throw new InvalidOperationException("The remote deletion receipt did not preserve the original request time.");
            if (status is { State: "complete", CompletedAt: { } completed } && completed >= status.RequestedAt)
                return;
            if (status is not { State: "pending", CompletedAt: null })
                throw new InvalidOperationException("The deletion status returned an invalid state transition.");
            await Task.Delay(TimeSpan.FromSeconds(2), stop);
        }
    }

    private static async Task ExpectStatusAsync(Task request, HttpStatusCode status, string? code = null)
    {
        try { await request; }
        catch (BackendException error) when (error.Status == status && (code is null || error.Code == code)) { return; }
        throw new InvalidOperationException($"Expected HTTP {(int)status} from the account data operation.");
    }
}
