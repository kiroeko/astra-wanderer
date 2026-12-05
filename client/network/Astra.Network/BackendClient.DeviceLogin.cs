namespace Astra.Network;

public sealed record BackendRoomHandoff(string RoomId, string CharacterId, string ResumeToken)
{
    public override string ToString() => $"Seat handoff for room {RoomId}";
}

public sealed record BackendDeviceLogin(string? ConfirmSession, BackendRoomHandoff? Handoff);

public sealed partial class BackendClient
{
    public async Task<BackendDeviceLogin> LoginGameDeviceAsync(string username, string password, string? replaceSession,
        CancellationToken stop = default)
    {
        await _sessionLock.WaitAsync(stop);
        try
        {
            var result = await SendAsync<BackendSession>(HttpMethod.Post, "v1/sessions",
                new { Username = username, Password = password, ReplaceSession = replaceSession }, null, stop);
            if (result.ConfirmSession is { Length: > 0 } confirmation)
                return new(confirmation, null);
            if (string.IsNullOrEmpty(result.AccessToken) || string.IsNullOrEmpty(result.RefreshToken))
                throw new System.Text.Json.JsonException("The login response did not contain credentials.");
            Session = result with { Handoff = null };
            return new(null, result.Handoff);
        }
        finally { _sessionLock.Release(); }
    }

    public async Task<BackendGrant> RoomHandoffAsync(BackendRoomHandoff handoff, CancellationToken stop = default)
    {
        var path = $"v1/rooms/{Uri.EscapeDataString(handoff.RoomId)}/session-handoff/{Uri.EscapeDataString(handoff.CharacterId)}";
        var grant = await AuthorizedAsync<BackendGrant>(HttpMethod.Get, path, null, stop);
        return string.IsNullOrEmpty(grant.Ticket) ? grant with { ResumeToken = handoff.ResumeToken } : grant;
    }
}
