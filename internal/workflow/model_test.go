package workflow_test

import (
	"encoding/xml"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/example/camunda-order-automation/internal/domain"
)

type flowNode struct {
	ID             string   `xml:"id,attr"`
	Name           string   `xml:"name,attr"`
	Default        string   `xml:"default,attr"`
	AttachedToRef  string   `xml:"attachedToRef,attr"`
	CancelActivity *bool    `xml:"cancelActivity,attr"`
	Incoming       []string `xml:"incoming"`
	Outgoing       []string `xml:"outgoing"`
	nodeType       string
}

type sequenceFlow struct {
	ID        string `xml:"id,attr"`
	Name      string `xml:"name,attr"`
	SourceRef string `xml:"sourceRef,attr"`
	TargetRef string `xml:"targetRef,attr"`
	Condition string `xml:"conditionExpression"`
}

type bounds struct {
	X      float64 `xml:"x,attr"`
	Y      float64 `xml:"y,attr"`
	Width  float64 `xml:"width,attr"`
	Height float64 `xml:"height,attr"`
}

type bpmnShape struct {
	ID          string `xml:"id,attr"`
	BPMNElement string `xml:"bpmnElement,attr"`
	Bounds      bounds `xml:"Bounds"`
}

type waypoint struct {
	X float64 `xml:"x,attr"`
	Y float64 `xml:"y,attr"`
}

type bpmnEdge struct {
	ID          string     `xml:"id,attr"`
	BPMNElement string     `xml:"bpmnElement,attr"`
	Waypoints   []waypoint `xml:"waypoint"`
	Label       *struct {
		Bounds bounds `xml:"Bounds"`
	} `xml:"BPMNLabel"`
}

type bpmnDocument struct {
	Errors []struct {
		ID        string `xml:"id,attr"`
		ErrorCode string `xml:"errorCode,attr"`
	} `xml:"error"`
	Messages []struct {
		ID   string `xml:"id,attr"`
		Name string `xml:"name,attr"`
	} `xml:"message"`
	Process struct {
		ID                 string         `xml:"id,attr"`
		StartEvents        []flowNode     `xml:"startEvent"`
		EndEvents          []flowNode     `xml:"endEvent"`
		ServiceTasks       []flowNode     `xml:"serviceTask"`
		BusinessRuleTasks  []flowNode     `xml:"businessRuleTask"`
		ScriptTasks        []flowNode     `xml:"scriptTask"`
		UserTasks          []flowNode     `xml:"userTask"`
		BoundaryEvents     []flowNode     `xml:"boundaryEvent"`
		CatchEvents        []flowNode     `xml:"intermediateCatchEvent"`
		ExclusiveGateways  []flowNode     `xml:"exclusiveGateway"`
		ParallelGateways   []flowNode     `xml:"parallelGateway"`
		InclusiveGateways  []flowNode     `xml:"inclusiveGateway"`
		EventBasedGateways []flowNode     `xml:"eventBasedGateway"`
		SequenceFlows      []sequenceFlow `xml:"sequenceFlow"`
	} `xml:"process"`
	Diagram struct {
		Plane struct {
			BPMNElement string      `xml:"bpmnElement,attr"`
			Shapes      []bpmnShape `xml:"BPMNShape"`
			Edges       []bpmnEdge  `xml:"BPMNEdge"`
		} `xml:"BPMNPlane"`
	} `xml:"BPMNDiagram"`
}

func TestBPMNAndDMNModelsValidAndConsistent(t *testing.T) {
	t.Parallel()

	bpmnBytes, err := os.ReadFile("../../bpmn/order-processing.bpmn")
	if err != nil {
		t.Fatalf("read order-processing.bpmn: %v", err)
	}
	var doc bpmnDocument
	if err := xml.Unmarshal(bpmnBytes, &doc); err != nil {
		t.Fatalf("parse order-processing.bpmn: %v", err)
	}
	if doc.Process.ID != domain.ProcessOrderProcessing {
		t.Errorf("unexpected process id %q", doc.Process.ID)
	}
	if len(doc.Errors) != 1 || doc.Errors[0].ErrorCode != domain.ErrCodePaymentFailed {
		t.Fatalf("expected one error with code %q, got %+v", domain.ErrCodePaymentFailed, doc.Errors)
	}
	if len(doc.Messages) != 1 || doc.Messages[0].Name != domain.MessagePaymentConfirmed {
		t.Fatalf("expected one message %q, got %+v", domain.MessagePaymentConfirmed, doc.Messages)
	}

	nodes := map[string]*flowNode{}
	addNodes := func(nodeType string, list []flowNode) {
		for i := range list {
			list[i].nodeType = nodeType
			if _, exists := nodes[list[i].ID]; exists {
				t.Errorf("duplicate node id %q", list[i].ID)
			}
			nodes[list[i].ID] = &list[i]
		}
	}
	addNodes("startEvent", doc.Process.StartEvents)
	addNodes("endEvent", doc.Process.EndEvents)
	addNodes("serviceTask", doc.Process.ServiceTasks)
	addNodes("businessRuleTask", doc.Process.BusinessRuleTasks)
	addNodes("scriptTask", doc.Process.ScriptTasks)
	addNodes("userTask", doc.Process.UserTasks)
	addNodes("boundaryEvent", doc.Process.BoundaryEvents)
	addNodes("intermediateCatchEvent", doc.Process.CatchEvents)
	addNodes("exclusiveGateway", doc.Process.ExclusiveGateways)
	addNodes("parallelGateway", doc.Process.ParallelGateways)
	addNodes("inclusiveGateway", doc.Process.InclusiveGateways)
	addNodes("eventBasedGateway", doc.Process.EventBasedGateways)
	if len(nodes) == 0 {
		t.Fatal("expected process nodes")
	}

	flows := map[string]sequenceFlow{}
	for _, f := range doc.Process.SequenceFlows {
		if _, exists := flows[f.ID]; exists {
			t.Errorf("duplicate sequence flow id %q", f.ID)
		}
		flows[f.ID] = f
		source, okSource := nodes[f.SourceRef]
		target, okTarget := nodes[f.TargetRef]
		if !okSource || !okTarget {
			t.Errorf("flow %q references missing node source=%q target=%q", f.ID, f.SourceRef, f.TargetRef)
			continue
		}
		if !contains(source.Outgoing, f.ID) {
			t.Errorf("flow %q missing from source %q outgoing %v", f.ID, source.ID, source.Outgoing)
		}
		if !contains(target.Incoming, f.ID) {
			t.Errorf("flow %q missing from target %q incoming %v", f.ID, target.ID, target.Incoming)
		}
	}
	if len(flows) != 38 {
		t.Errorf("expected 38 sequence flows, got %d", len(flows))
	}

	for id, node := range nodes {
		for _, in := range node.Incoming {
			f, ok := flows[in]
			if !ok || f.TargetRef != id {
				t.Errorf("node %q incoming %q does not target node", id, in)
			}
		}
		for _, out := range node.Outgoing {
			f, ok := flows[out]
			if !ok || f.SourceRef != id {
				t.Errorf("node %q outgoing %q does not originate at node", id, out)
			}
		}
		if node.nodeType == "startEvent" && len(node.Incoming) != 0 {
			t.Errorf("start event %q must not have incoming flows", id)
		}
		if node.nodeType == "endEvent" && len(node.Outgoing) != 0 {
			t.Errorf("end event %q must not have outgoing flows", id)
		}
		if node.nodeType == "boundaryEvent" {
			host, ok := nodes[node.AttachedToRef]
			if !ok {
				t.Errorf("boundary event %q attached to missing node %q", id, node.AttachedToRef)
			} else if host.nodeType != "serviceTask" && host.nodeType != "userTask" {
				t.Errorf("boundary event %q attached to unsupported host type %q", id, host.nodeType)
			}
			if node.CancelActivity == nil {
				t.Errorf("boundary event %q missing cancelActivity", id)
			}
		}
		if isGateway(node.nodeType) {
			validateGatewayFlows(t, *node, flows)
		}
	}

	requiresApproval := requireNode(t, nodes, "Gateway_RequiresApproval")
	if requiresApproval.Default != "Flow_NeedsApproval" {
		t.Errorf("Gateway_RequiresApproval must fail closed to Flow_NeedsApproval, got default %q", requiresApproval.Default)
	}
	if flows["Flow_NeedsApproval"].Condition != "" {
		t.Errorf("default approval flow must not carry a condition, got %q", flows["Flow_NeedsApproval"].Condition)
	}
	if got := flows["Flow_NoApproval"].Condition; !strings.Contains(got, "pricing.requiresApproval = false") || flows["Flow_NoApproval"].TargetRef != "Gateway_MergeBeforePayment" {
		t.Errorf("Flow_NoApproval must require false and merge before payment, got %+v", flows["Flow_NoApproval"])
	}

	timeout := requireNode(t, nodes, "Event_ApprovalTimeout")
	if timeout.AttachedToRef != "Task_ManagerApproval" || timeout.CancelActivity == nil || !*timeout.CancelActivity {
		t.Errorf("approval timeout must interrupt manager approval: %+v", timeout)
	}
	if timeoutOut := flows["Flow_ApprovalTimeoutToRejection"]; timeoutOut.TargetRef != "EndEvent_OrderRejected" {
		t.Errorf("approval timeout must route to rejection, got %+v", timeoutOut)
	}
	rejection := requireNode(t, nodes, "EndEvent_OrderRejected")
	for _, flowID := range []string{"Flow_InvalidOrder", "Flow_ManagerRejected", "Flow_ApprovalTimeoutToRejection"} {
		if !contains(rejection.Incoming, flowID) {
			t.Errorf("rejection end is missing incoming flow %q", flowID)
		}
	}
	managerDecision := requireNode(t, nodes, "Gateway_ManagerDecision")
	if managerDecision.Default != "Flow_ManagerRejected" {
		t.Errorf("manager decision must default to rejection, got %q", managerDecision.Default)
	}
	paymentStatus := requireNode(t, nodes, "Gateway_PaymentStatus")
	if paymentStatus.Default != "Flow_PaymentNotConfirmed" {
		t.Errorf("payment status gateway default = %q", paymentStatus.Default)
	}
	if !strings.Contains(flows["Flow_PaymentStatusOK"].Condition, `paymentStatus = "CONFIRMED"`) {
		t.Errorf("payment confirmation guard missing: %q", flows["Flow_PaymentStatusOK"].Condition)
	}

	// Every job type must be present in the process definition.
	rawBPMN := string(bpmnBytes)
	for _, jt := range domain.AllJobTypes() {
		if !strings.Contains(rawBPMN, `type="`+jt+`"`) {
			t.Errorf("missing job type %q in BPMN", jt)
		}
	}
	for _, token := range []string{
		`decisionId="` + domain.DecisionDiscountRules + `"`,
		`zeebe:script`,
		`zeebe:userTask`,
		`cancelActivity="false"`,
		`Gateway_PaymentStatus`,
	} {
		if !strings.Contains(rawBPMN, token) {
			t.Errorf("missing BPMN token %q", token)
		}
	}
	if strings.Contains(rawBPMN, "EndEvent_ApprovalTimedOut") {
		t.Error("stale approval timeout end event must not remain")
	}

	validateBPMNDI(t, doc, nodes, flows)

	dmnBytes, err := os.ReadFile("../../bpmn/discount-rules.dmn")
	if err != nil {
		t.Fatalf("read discount-rules.dmn: %v", err)
	}
	var dmn struct {
		Decision struct {
			ID            string `xml:"id,attr"`
			DecisionTable struct {
				HitPolicy string `xml:"hitPolicy,attr"`
				Inputs    []struct {
					Expression struct {
						Text string `xml:"text"`
					} `xml:"inputExpression"`
				} `xml:"input"`
				Outputs []struct {
					Name string `xml:"name,attr"`
				} `xml:"output"`
				Rules []struct {
					Inputs []struct {
						Text string `xml:"text"`
					} `xml:"inputEntry"`
					Outputs []struct {
						Text string `xml:"text"`
					} `xml:"outputEntry"`
				} `xml:"rule"`
			} `xml:"decisionTable"`
		} `xml:"decision"`
	}
	if err := xml.Unmarshal(dmnBytes, &dmn); err != nil {
		t.Fatalf("parse discount-rules.dmn: %v", err)
	}
	if dmn.Decision.ID != domain.DecisionDiscountRules {
		t.Errorf("unexpected decision id %q", dmn.Decision.ID)
	}
	table := dmn.Decision.DecisionTable
	if table.HitPolicy != "FIRST" {
		t.Errorf("expected FIRST hit policy, got %q", table.HitPolicy)
	}
	if len(table.Inputs) != 2 || len(table.Outputs) != 2 || len(table.Rules) != 5 {
		t.Fatalf("unexpected DMN shape inputs=%d outputs=%d rules=%d", len(table.Inputs), len(table.Outputs), len(table.Rules))
	}
	if strings.TrimSpace(table.Inputs[0].Expression.Text) != "customerTier" || strings.TrimSpace(table.Inputs[1].Expression.Text) != "amount" {
		t.Errorf("unexpected DMN inputs: %+v", table.Inputs)
	}
	outputNames := []string{table.Outputs[0].Name, table.Outputs[1].Name}
	if outputNames[0] != "discountRate" || outputNames[1] != "approvalThreshold" {
		t.Errorf("unexpected DMN outputs: %v", outputNames)
	}
	tiersSeen := map[string]bool{}
	for i, rule := range table.Rules {
		if len(rule.Inputs) != 2 || len(rule.Outputs) != 2 {
			t.Errorf("rule %d has wrong entry counts", i)
			continue
		}
		for _, in := range rule.Inputs {
			tiersSeen[strings.TrimSpace(in.Text)] = true
		}
		for _, out := range rule.Outputs {
			if _, err := parseFloat(strings.TrimSpace(out.Text)); err != nil {
				t.Errorf("rule %d output %q: %v", i, out.Text, err)
			}
		}
	}
	for _, tier := range []string{`"VIP"`, `"GOLD"`} {
		if !tiersSeen[tier] {
			t.Errorf("DMN missing tier condition %s", tier)
		}
	}
}

func validateGatewayFlows(t *testing.T, gw flowNode, flows map[string]sequenceFlow) {
	t.Helper()
	if gw.Default != "" && !contains(gw.Outgoing, gw.Default) {
		t.Errorf("gateway %q default flow %q is not in outgoing flows", gw.ID, gw.Default)
	}
	if len(gw.Outgoing) <= 1 {
		return
	}
	switch gw.nodeType {
	case "exclusiveGateway", "inclusiveGateway":
		for _, flowID := range gw.Outgoing {
			f, ok := flows[flowID]
			if !ok {
				t.Errorf("gateway %q references missing outgoing %q", gw.ID, flowID)
				continue
			}
			isDefault := gw.Default == flowID
			if isDefault {
				if strings.TrimSpace(f.Condition) != "" {
					t.Errorf("gateway %q default flow %q must not have a condition", gw.ID, flowID)
				}
			} else if strings.TrimSpace(f.Condition) == "" {
				t.Errorf("gateway %q non-default flow %q is missing a condition", gw.ID, flowID)
			}
		}
	case "parallelGateway", "eventBasedGateway":
		for _, flowID := range gw.Outgoing {
			f, ok := flows[flowID]
			if !ok {
				t.Errorf("gateway %q references missing outgoing %q", gw.ID, flowID)
				continue
			}
			if strings.TrimSpace(f.Condition) != "" {
				t.Errorf("%s %q outgoing flow %q must not have a condition", gw.nodeType, gw.ID, flowID)
			}
		}
	}
}

func validateBPMNDI(t *testing.T, doc bpmnDocument, nodes map[string]*flowNode, flows map[string]sequenceFlow) {
	t.Helper()
	plane := doc.Diagram.Plane
	if plane.BPMNElement != doc.Process.ID {
		t.Errorf("diagram plane references %q, want %q", plane.BPMNElement, doc.Process.ID)
	}
	if len(plane.Shapes) != len(nodes) {
		t.Errorf("diagram has %d shapes for %d nodes", len(plane.Shapes), len(nodes))
	}
	shapeByElement := map[string]bpmnShape{}
	for _, shape := range plane.Shapes {
		if _, ok := nodes[shape.BPMNElement]; !ok {
			t.Errorf("shape %q references missing node %q", shape.ID, shape.BPMNElement)
		}
		if _, dup := shapeByElement[shape.BPMNElement]; dup {
			t.Errorf("duplicate shape for element %q", shape.BPMNElement)
		}
		shapeByElement[shape.BPMNElement] = shape
		if shape.Bounds.Width <= 0 || shape.Bounds.Height <= 0 {
			t.Errorf("shape %q has non-positive bounds %+v", shape.ID, shape.Bounds)
		}
	}
	for id, node := range nodes {
		if _, ok := shapeByElement[id]; !ok {
			t.Errorf("node %q is missing diagram shape", id)
			continue
		}
		if node.nodeType == "boundaryEvent" {
			host, ok := shapeByElement[node.AttachedToRef]
			if !ok {
				continue
			}
			child := shapeByElement[id].Bounds
			cx := child.X + child.Width/2
			cy := child.Y + child.Height/2
			h := host.Bounds
			onVertical := (math.Abs(cx-h.X) < 0.01 || math.Abs(cx-(h.X+h.Width)) < 0.01) && cy >= h.Y-0.01 && cy <= h.Y+h.Height+0.01
			onHorizontal := (math.Abs(cy-h.Y) < 0.01 || math.Abs(cy-(h.Y+h.Height)) < 0.01) && cx >= h.X-0.01 && cx <= h.X+h.Width+0.01
			if !onVertical && !onHorizontal {
				t.Errorf("boundary event %q is not positioned on host %q border", id, node.AttachedToRef)
			}
		}
	}

	if len(plane.Edges) != len(flows) {
		t.Errorf("diagram has %d edges for %d sequence flows", len(plane.Edges), len(flows))
	}
	edgeByFlow := map[string]bpmnEdge{}
	for _, edge := range plane.Edges {
		flow, ok := flows[edge.BPMNElement]
		if !ok {
			t.Errorf("edge %q references missing sequence flow %q", edge.ID, edge.BPMNElement)
			continue
		}
		if _, dup := edgeByFlow[edge.BPMNElement]; dup {
			t.Errorf("duplicate edge for sequence flow %q", edge.BPMNElement)
		}
		edgeByFlow[edge.BPMNElement] = edge
		if len(edge.Waypoints) < 2 {
			t.Errorf("edge %q must have at least two waypoints", edge.ID)
		}
		if flow.Name != "" {
			if edge.Label == nil || edge.Label.Bounds.Width <= 0 || edge.Label.Bounds.Height <= 0 {
				t.Errorf("named flow %q edge %q is missing a visible label", flow.ID, edge.ID)
			}
		}
	}
	for id := range flows {
		if _, ok := edgeByFlow[id]; !ok {
			t.Errorf("sequence flow %q is missing diagram edge", id)
		}
	}
	for _, edge := range plane.Edges {
		for i := 0; i+1 < len(edge.Waypoints); i++ {
			from, to := edge.Waypoints[i], edge.Waypoints[i+1]
			for _, shape := range plane.Shapes {
				if segmentCrossesRectInterior(from, to, shape.Bounds) {
					t.Errorf("edge %q segment (%v,%v)-(%v,%v) crosses shape %q", edge.ID, from.X, from.Y, to.X, to.Y, shape.ID)
				}
			}
		}
		if edge.Label != nil {
			for _, shape := range plane.Shapes {
				if rectsOverlapInterior(edge.Label.Bounds, shape.Bounds) {
					t.Errorf("edge %q label overlaps shape %q", edge.ID, shape.ID)
				}
			}
		}
	}
}

const geometryEpsilon = 0.01

func segmentCrossesRectInterior(from, to waypoint, bounds bounds) bool {
	left, right := bounds.X+geometryEpsilon, bounds.X+bounds.Width-geometryEpsilon
	top, bottom := bounds.Y+geometryEpsilon, bounds.Y+bounds.Height-geometryEpsilon
	switch {
	case math.Abs(from.X-to.X) < geometryEpsilon:
		if from.X <= left || from.X >= right {
			return false
		}
		lo, hi := math.Min(from.Y, to.Y), math.Max(from.Y, to.Y)
		return lo < bottom && hi > top
	case math.Abs(from.Y-to.Y) < geometryEpsilon:
		if from.Y <= top || from.Y >= bottom {
			return false
		}
		lo, hi := math.Min(from.X, to.X), math.Max(from.X, to.X)
		return lo < right && hi > left
	default:
		return false
	}
}

func rectsOverlapInterior(a, b bounds) bool {
	return a.X < b.X+b.Width-geometryEpsilon &&
		a.X+a.Width > b.X+geometryEpsilon &&
		a.Y < b.Y+b.Height-geometryEpsilon &&
		a.Y+a.Height > b.Y+geometryEpsilon
}

func requireNode(t *testing.T, nodes map[string]*flowNode, id string) flowNode {
	t.Helper()
	node, ok := nodes[id]
	if !ok {
		t.Fatalf("missing node %q", id)
	}
	return *node
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func isGateway(nodeType string) bool {
	switch nodeType {
	case "exclusiveGateway", "parallelGateway", "inclusiveGateway", "eventBasedGateway":
		return true
	default:
		return false
	}
}

func parseFloat(s string) (float64, error) {
	var value float64
	if _, err := fmt.Sscanf(s, "%g", &value); err != nil {
		return 0, err
	}
	return value, nil
}
