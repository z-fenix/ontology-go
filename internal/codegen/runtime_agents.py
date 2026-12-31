# ---------------------------------------------------------------------------
# Governed AI Agents Runtime (emitted only when AgentTypes are in SDK scope)
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class AgentContentBlock:
    type: str
    text: Optional[str] = None
    thinking: Optional[str] = None
    tool_use_id: Optional[str] = None
    tool_name: Optional[str] = None
    tool_input: Optional[JSONObject] = None
    tool_output: Optional[str] = None
    is_error: bool = False


@dataclass(frozen=True)
class AgentSession:
    session_id: str
    ontology: str
    actor_id: str
    permission_mode: str
    status: str
    title: str
    created_at: str
    updated_at: str
    org_id: Optional[str] = None
    agent_type: Optional[str] = None
    agent_version: int = 0
    task_id: Optional[str] = None
    provider_name: Optional[str] = None
    model_name: Optional[str] = None
    active_scenario_id: Optional[str] = None
    total_input_tokens: int = 0
    total_output_tokens: int = 0
    total_cost_cny: float = 0.0


@dataclass(frozen=True)
class AgentMessage:
    message_id: str
    session_id: str
    seq: int
    role: str
    content: List[AgentContentBlock]
    created_at: str
    turn_id: Optional[str] = None


@dataclass(frozen=True)
class AgentFeedback:
    id: str
    ontology: str
    session_id: str
    message_id: str
    actor: str
    rating: str
    reason_tags: Tuple[str, ...]
    redacted_input: str
    redacted_output: str
    status: str
    created_at: str
    updated_at: str
    agent_type: Optional[str] = None
    comment: Optional[str] = None
    golden_correction: Optional[str] = None


@dataclass(frozen=True)
class AgentSendResult:
    session: AgentSession
    answer: Optional[str] = None
    status: Optional[str] = None
    messages: List[AgentMessage] = field(default_factory=list)
    approvals: List[JSONObject] = field(default_factory=list)


@dataclass(frozen=True)
class AgentSessionDetail:
    session: AgentSession
    messages: List[AgentMessage] = field(default_factory=list)
    feedback: List[AgentFeedback] = field(default_factory=list)


def _agent_session(d: Mapping[str, Any]) -> AgentSession:
    return AgentSession(
        session_id=str(d.get("sessionId", "")),
        ontology=str(d.get("ontology", "")),
        actor_id=str(d.get("actorId", "")),
        permission_mode=str(d.get("permissionMode", "")),
        status=str(d.get("status", "")),
        title=str(d.get("title", "")),
        created_at=str(d.get("createdAt", "")),
        updated_at=str(d.get("updatedAt", "")),
        org_id=_str(d.get("orgId")),
        agent_type=_str(d.get("agentType")),
        agent_version=_int(d.get("agentVersion")),
        task_id=_str(d.get("taskId")),
        provider_name=_str(d.get("providerName")),
        model_name=_str(d.get("modelName")),
        active_scenario_id=_str(d.get("activeScenarioId")),
        total_input_tokens=_int(d.get("totalInputTokens")),
        total_output_tokens=_int(d.get("totalOutputTokens")),
        total_cost_cny=_float(d.get("totalCostCny")),
    )


def _agent_message(d: Mapping[str, Any]) -> AgentMessage:
    blocks: List[AgentContentBlock] = []
    for raw in (_dict(x) for x in _list(d.get("content"))):
        ti = raw.get("toolInput")
        blocks.append(AgentContentBlock(
            type=str(raw.get("type", "")),
            text=_str(raw.get("text")),
            thinking=_str(raw.get("thinking")),
            tool_use_id=_str(raw.get("toolUseId")),
            tool_name=_str(raw.get("toolName")),
            tool_input=_dict(ti) if isinstance(ti, dict) else None,
            tool_output=_str(raw.get("toolOutput")),
            is_error=bool(raw.get("isError", False)),
        ))
    return AgentMessage(
        message_id=str(d.get("messageId", "")),
        session_id=str(d.get("sessionId", "")),
        seq=_int(d.get("seq")),
        role=str(d.get("role", "")),
        content=blocks,
        created_at=str(d.get("createdAt", "")),
        turn_id=_str(d.get("turnId")),
    )


def _agent_feedback(d: Mapping[str, Any]) -> AgentFeedback:
    return AgentFeedback(
        id=str(d.get("id", "")),
        ontology=str(d.get("ontology", "")),
        session_id=str(d.get("sessionId", "")),
        message_id=str(d.get("messageId", "")),
        actor=str(d.get("actor", "")),
        rating=str(d.get("rating", "")),
        reason_tags=tuple(str(x) for x in _list(d.get("reasonTags"))),
        redacted_input=str(d.get("redactedInput", "")),
        redacted_output=str(d.get("redactedOutput", "")),
        status=str(d.get("status", "")),
        created_at=str(d.get("createdAt", "")),
        updated_at=str(d.get("updatedAt", "")),
        agent_type=_str(d.get("agentType")),
        comment=_str(d.get("comment")),
        golden_correction=_str(d.get("goldenCorrection")),
    )


class TypedAgentClient:
    """Strongly-typed client bound to one declared AgentType on agent-service (/api/v1/agent)."""

    def __init__(self, t: Transport, api_name: str) -> None:
        self._t = t
        self.api_name = api_name

    def create_session(self, *, title: Optional[str] = None, permission_mode: Optional[str] = None,
                       provider: Optional[str] = None, model: Optional[str] = None,
                       task_id: Optional[str] = None, agent_version: Optional[int] = None) -> AgentSession:
        """Creates a governed session bound to this ontology and AgentType."""
        body: JSONObject = {"ontology": self._t.ontology, "agentType": self.api_name}
        if title:
            body["title"] = title
        if permission_mode:
            body["permissionMode"] = permission_mode
        if provider:
            body["provider"] = provider
        if model:
            body["model"] = model
        if task_id:
            body["taskId"] = task_id
        if agent_version is not None:
            body["agentVersion"] = agent_version
        return _agent_session(self._t.request("agent", "POST", "/sessions", body))

    def get_session(self, session_id: str) -> AgentSessionDetail:
        """Reads session metadata, message history, and recorded feedback."""
        d = self._t.request("agent", "GET", "/sessions/" + _q(session_id))
        return AgentSessionDetail(
            session=_agent_session(_dict(d.get("session"))),
            messages=[_agent_message(_dict(m)) for m in _list(d.get("messages"))],
            feedback=[_agent_feedback(_dict(f)) for f in _list(d.get("feedback"))],
        )

    def send_message(self, session_id: str, text: str, *, sync: bool = True,
                     permission_mode: Optional[str] = None, provider: Optional[str] = None,
                     model: Optional[str] = None) -> AgentSendResult:
        """Sends a user message to the session (sync=True by default)."""
        body: JSONObject = {"text": text, "sync": sync}
        if permission_mode:
            body["permissionMode"] = permission_mode
        if provider:
            body["provider"] = provider
        if model:
            body["model"] = model
        d = self._t.request("agent", "POST", "/sessions/" + _q(session_id) + "/messages", body)
        return AgentSendResult(
            session=_agent_session(_dict(d.get("session"))),
            answer=_str(d.get("answer")),
            status=_str(d.get("status")),
            messages=[_agent_message(_dict(m)) for m in _list(d.get("messages"))],
            approvals=[_dict(a) for a in _list(d.get("approvals"))],
        )

    def submit_feedback(self, session_id: str, message_id: str, *, rating: Literal["UP", "DOWN"],
                        reason_tags: Sequence[str] = (), comment: Optional[str] = None,
                        golden_correction: Optional[str] = None) -> AgentFeedback:
        """Submits thumbs up/down feedback and optional golden correction for PII-redacted EvalSuite promotion."""
        body: JSONObject = {"rating": rating}
        if reason_tags:
            body["reasonTags"] = list(reason_tags)
        if comment is not None:
            body["comment"] = comment
        if golden_correction is not None:
            body["goldenCorrection"] = golden_correction
        d = self._t.request(
            "agent",
            "POST",
            "/sessions/" + _q(session_id) + "/messages/" + _q(message_id) + "/feedback",
            body,
        )
        return _agent_feedback(d)

    def clarify(self, session_id: str, clarification_id: str, answers: Mapping[str, Any], *,
                sync: bool = True) -> AgentSendResult:
        """Submits structured clarification answers to resume a WAITING_CLARIFICATION session."""
        body: JSONObject = {
            "clarificationId": clarification_id,
            "answers": dict(answers),
            "sync": sync,
        }
        d = self._t.request("agent", "POST", "/sessions/" + _q(session_id) + "/clarify", body)
        return AgentSendResult(
            session=_agent_session(_dict(d.get("session"))),
            answer=_str(d.get("answer")),
            status=_str(d.get("status")),
            messages=[_agent_message(_dict(m)) for m in _list(d.get("messages"))],
            approvals=[_dict(a) for a in _list(d.get("approvals"))],
        )
