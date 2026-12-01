using System.Net;
using System.Net.Http.Headers;
using System.Net.Http.Json;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendSession(string Id, string DisplayName, string AccessToken, string RefreshToken,
    DateTimeOffset AccessExpires)
{
    public bool Guest { get; init; }
    public string? Username { get; init; }
    public string? ConfirmSession { get; init; }
    public BackendRoomHandoff? Handoff { get; init; }
    public override string ToString() => $"Backend account {Id}";
}

public sealed record BackendTemplate(string Key, string Name)
{
    public bool RequiresAcquisition { get; init; }
}
public sealed record BackendMode(string Key, int Capacity, string? Name = null)
{
    public bool PersonalWorld { get; init; }
    public string[]? NumericProperties { get; init; }
    public IReadOnlyDictionary<string, string[]>? StringProperties { get; init; }
    public string[]? Labels { get; init; }
}
public sealed record BackendCharacter(string Id, string Name, string Template, ulong Revision, BackendCharacterSave? Save = null);
public sealed record BackendCharacterSave(uint FormatVersion, JsonElement Data);
public sealed record BackendNode(string Id, string Api, string Udp, bool DirectIp, string? UdpIdentity = null);
public sealed record BackendRoom(string Id, string Name, string Mode, BackendNode Node, int Capacity,
    int Connected, int Reconnecting, int Reserved, bool Accepting)
{
    public string? Owner { get; init; }
    public string? WorldId { get; init; }
    public bool Personal { get; init; }
    public bool Unlisted { get; init; }
    public Dictionary<string, string>? Labels { get; init; }
}

public sealed record BackendGrant(BackendRoom Room, string CharacterId, string Ticket, DateTimeOffset ExpiresAt, BackendMap? Map = null)
{
    public string? AuthorityGeneration { get; init; }
    public string? ResumeToken { get; init; }
    public override string ToString() => $"Reservation for room {Room.Id}";

    public byte[] GetTicketBytes() => DecodeSeatToken(Ticket);
    public byte[] GetResumeTokenBytes() => ResumeToken is { } token ? DecodeSeatToken(token) : [];

    private static byte[] DecodeSeatToken(string encoded)
    {
        if (encoded.Length != 43)
            throw new FormatException("Invalid room credential.");
        var ticket = Convert.FromBase64String(encoded.Replace('-', '+').Replace('_', '/') + "=");
        if (ticket.Length != 32)
            throw new FormatException("Invalid room credential.");
        return ticket;
    }
}

public sealed class BackendException(HttpStatusCode status, string code, Exception? inner = null) : Exception(code, inner)
{
    public HttpStatusCode Status { get; } = status;
    public string Code { get; } = code;
}

/// <summary>Account and room operations over HTTP. Real-time traffic remains in GameClient.</summary>
public sealed partial class BackendClient : IDisposable
{
    private static readonly JsonSerializerOptions JsonOptions = new(JsonSerializerDefaults.Web)
    {
        PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower,
    };

    private readonly HttpClient _http;
    private readonly SemaphoreSlim _sessionLock = new(1);

    public Uri Origin => _http.BaseAddress!;

    public BackendClient(string origin, string? releaseManifestSha256 = null)
        : this(origin, releaseManifestSha256, new()) { }

    internal BackendClient(string origin, string? releaseManifestSha256, HttpClientHandler handler)
    {
        if (!Uri.TryCreate(origin, UriKind.Absolute, out var address) ||
            (address.Scheme != Uri.UriSchemeHttps && !(address.Scheme == Uri.UriSchemeHttp && address.IsLoopback)) ||
            address.AbsolutePath != "/" || address.UserInfo.Length != 0 || address.Query.Length != 0 || address.Fragment.Length != 0)
            throw new ArgumentException("Enter an HTTPS server origin or a local HTTP address.", nameof(origin));
        if (releaseManifestSha256 is not null && (releaseManifestSha256.Length != 64 ||
            releaseManifestSha256.Any(value => value is not (>= '0' and <= '9' or >= 'a' and <= 'f'))))
            throw new ArgumentException("The release manifest must be a lowercase SHA-256 digest.", nameof(releaseManifestSha256));
        handler.AllowAutoRedirect = false;
        _http = new HttpClient(handler)
        {
            BaseAddress = address,
            Timeout = TimeSpan.FromSeconds(8),
        };
        if (releaseManifestSha256 is not null)
            _http.DefaultRequestHeaders.Add("Astra-Client-Release", releaseManifestSha256);
    }

    public BackendSession? Session { get; private set; }

    public async Task CheckReleaseAsync(CancellationToken stop = default) =>
        await SendAsync<object>(HttpMethod.Get, "v1/client/release", null, null, stop);

    public async Task RegisterAsync(string username, string name, string password, string? email = null, CancellationToken stop = default) =>
        await SendAsync<JsonElement>(HttpMethod.Post, "v1/accounts",
            new { Username = username, DisplayName = name, Password = password, Email = email }, null, stop);

    public async Task LoginAsync(string username, string password, CancellationToken stop = default)
    {
        var result = await LoginGameDeviceAsync(username, password, null, stop);
        if (result.ConfirmSession is not null)
            throw new BackendException(HttpStatusCode.Conflict, "game_session_active");
    }

    public async Task LogoutAsync(CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, "v1/sessions/current", null, stop, endSession: true);

    public Task<BackendTemplate[]> TemplatesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendTemplate[]>(HttpMethod.Get, "v1/templates", null, stop);

    public Task<BackendCharacter[]> CharactersAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendCharacter[]>(HttpMethod.Get, "v1/characters", null, stop);

    public Task<BackendCharacter> CreateCharacterAsync(string name, string template, CancellationToken stop = default) =>
        AuthorizedAsync<BackendCharacter>(HttpMethod.Post, "v1/characters", new { Name = name, Template = template }, stop);

    public Task<BackendRoom[]> RoomsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendRoom[]>(HttpMethod.Get, "v1/rooms", null, stop);

    public Task<BackendMode[]> ModesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendMode[]>(HttpMethod.Get, "v1/modes", null, stop);

    public Task<BackendRoom> RoomAsync(string room, CancellationToken stop = default) =>
        AuthorizedAsync<BackendRoom>(HttpMethod.Get, $"v1/rooms/{Uri.EscapeDataString(room)}", null, stop);

    public Task<BackendRoom[]> LookupRoomsAsync(IReadOnlyList<string> ids, CancellationToken stop = default) =>
        AuthorizedAsync<BackendRoom[]>(HttpMethod.Post, "v1/rooms/lookup", new { Ids = ids }, stop);

    public Task<BackendRoom> CreateRoomAsync(string name, string mode, bool unlisted, CancellationToken stop = default) =>
        CreateRoomWithLabelsAsync(name, mode, unlisted, null, stop);

    public Task<BackendRoom> CreateRoomWithLabelsAsync(string name, string mode, bool unlisted,
        IReadOnlyDictionary<string, string>? labels, CancellationToken stop = default) =>
        AuthorizedAsync<BackendRoom>(HttpMethod.Post, "v1/rooms", new { Name = name, Mode = mode, Unlisted = unlisted, Labels = labels }, stop,
            idempotencyKey: Guid.NewGuid().ToString("N"));

    public Task<BackendGrant> JoinOrCreateAsync(string mode, string character, IReadOnlyDictionary<string, string>? labels = null,
        string? name = null, CancellationToken stop = default, string? region = null) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, "v1/rooms/join-or-create",
            new { Mode = mode, CharacterId = character, Labels = labels, Name = name, Region = region }, stop);

    public Task<BackendGrant> JoinExistingAsync(string mode, string character, IReadOnlyDictionary<string, string>? labels = null,
        CancellationToken stop = default, string? region = null) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, "v1/rooms/join",
            new { Mode = mode, CharacterId = character, Labels = labels, Region = region }, stop);

    public Task<BackendGrant> ReserveAsync(string room, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/rooms/{Uri.EscapeDataString(room)}/reservations",
            new { CharacterId = character }, stop);

    public async Task LeaveAsync(string room, string character, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete,
            $"v1/rooms/{Uri.EscapeDataString(room)}/members/{Uri.EscapeDataString(character)}", null, stop);

    public async Task CloseRoomAsync(string room, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, $"v1/rooms/{Uri.EscapeDataString(room)}", null, stop);

    public void Dispose() => _http.Dispose();

    private async Task<T> AuthorizedAsync<T>(HttpMethod method, string path, object? body, CancellationToken stop,
        string? idempotencyKey = null, bool endSession = false, HttpCompletionOption completion = HttpCompletionOption.ResponseContentRead,
        Func<BackendSession, T, BackendSession>? updateSession = null)
    {
        await _sessionLock.WaitAsync(stop);
        try
        {
            var session = await ActiveSessionAsync(stop);
            var result = await SendAsync<T>(method, path, body, session.AccessToken, stop, idempotencyKey, completion);
            if (endSession)
                Session = null;
            else if (updateSession is not null)
                Session = updateSession(session, result);
            return result;
        }
        catch (BackendException error) when (error.Status == HttpStatusCode.Unauthorized)
        {
            Session = null;
            throw;
        }
        finally { _sessionLock.Release(); }
    }

    private async Task<BackendSession> ActiveSessionAsync(CancellationToken stop)
    {
        var session = Session ?? throw new BackendException(HttpStatusCode.Unauthorized, "unauthorized");
        if (session.AccessExpires <= DateTimeOffset.UtcNow.AddSeconds(15))
            Session = session = await SendAsync<BackendSession>(HttpMethod.Post, "v1/sessions/refresh",
                new { session.RefreshToken }, null, stop);
        return session;
    }

    private async Task<T> SendAsync<T>(HttpMethod method, string path, object? body, string? token, CancellationToken stop,
        string? idempotencyKey = null, HttpCompletionOption completion = HttpCompletionOption.ResponseContentRead)
    {
        using var request = new HttpRequestMessage(method, path);
        if (body is not null)
            request.Content = JsonContent.Create(body, options: JsonOptions);
        if (token is not null)
            request.Headers.Authorization = new AuthenticationHeaderValue("Bearer", token);
        if (idempotencyKey is not null)
            request.Headers.Add("Idempotency-Key", idempotencyKey);
        using var response = await _http.SendAsync(request, completion, stop);
        if (response.StatusCode == HttpStatusCode.NoContent)
            return default!;
        await EnsureSuccessAsync(response, stop);
        return await response.Content.ReadFromJsonAsync<T>(JsonOptions, stop)
            ?? throw new JsonException("The backend returned an empty response.");
    }

    private static async Task EnsureSuccessAsync(HttpResponseMessage response, CancellationToken stop)
    {
        if (!response.IsSuccessStatusCode)
        {
            var code = response.StatusCode.ToString();
            try
            {
                var error = await response.Content.ReadFromJsonAsync<JsonElement>(JsonOptions, stop);
                if (error.ValueKind == JsonValueKind.Object && error.TryGetProperty("code", out var value) &&
                    value.ValueKind == JsonValueKind.String)
                    code = value.GetString() ?? code;
            }
            catch (JsonException) { }
            throw new BackendException(response.StatusCode, code);
        }
    }
}
